// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/config"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/store"
)

// operatorRefused is the status of `maturad operator` when it changed nothing because of what it was asked.
const operatorRefused exitStatus = 2

const operatorUsage = `usage: maturad operator add <email> [--name "First Last"] [--mail] [--existing]
       maturad operator remove <email>`

// refusal is an error that ends `maturad operator` with operatorRefused.
type refusal string

func (r refusal) Error() string { return string(r) }

func refusef(format string, a ...any) error { return refusal(fmt.Sprintf(format, a...)) }

// operatorCommand runs `maturad operator`: it gives or takes away the operator role, from the settings maturad serves
// with. What it did, and a new account's password, go to out; logs and what went wrong to errOut.
func operatorCommand(ctx context.Context, out, errOut io.Writer, args []string) error {
	log := slog.New(slog.NewJSONHandler(errOut, &slog.HandlerOptions{Level: &logLevel}))
	slog.SetDefault(log)
	err := changeOperator(ctx, out, errOut, log, args)
	if err == nil {
		return nil
	}
	fmt.Fprintln(errOut, "maturad operator:", err)
	var r refusal
	if errors.As(err, &r) {
		return operatorRefused
	}
	return exitStatus(1)
}

type operatorOptions struct {
	name           string
	mail, existing bool
}

func changeOperator(ctx context.Context, out, errOut io.Writer, log *slog.Logger, args []string) error {
	var opt operatorOptions
	flags := flag.NewFlagSet("maturad operator", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // what is wrong is said once, below
	flags.StringVar(&opt.name, "name", "", "the person's name, for a new account")
	flags.BoolVar(&opt.mail, "mail", false, "mail a link to set the password instead of printing one")
	flags.BoolVar(&opt.existing, "existing", false, "the person has an account: give it the role")
	var words []string
	for rest := args; ; { // flags may stand before and after the address
		if err := flags.Parse(rest); errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(errOut, operatorUsage)
			return nil
		} else if err != nil {
			return refusef("%v\n%s", err, operatorUsage)
		}
		if flags.NArg() == 0 {
			break
		}
		words, rest = append(words, flags.Arg(0)), flags.Args()[1:]
	}
	switch {
	case len(words) == 0 || (words[0] != "add" && words[0] != "remove"):
		return refusef("say add or remove\n%s", operatorUsage)
	case len(words) != 2:
		return refusef("give one email address\n%s", operatorUsage)
	case words[0] == "remove" && opt != operatorOptions{}:
		return refusef("remove takes no options\n%s", operatorUsage)
	case opt.existing && (opt.mail || opt.name != ""):
		return refusal("--existing changes nothing but the role: leave out --mail and --name")
	}
	email := strings.ToLower(words[1])
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email {
		return refusef("%q is not an email address", words[1])
	}

	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	if cfg.KeycloakSecret == "" {
		return refusal("Keycloak is not configured: set MATURA_KEYCLOAK_CLIENT_SECRET, and MATURA_KEYCLOAK_URL " +
			"where Keycloak is not reached at MATURA_ISSUER, as for the server")
	}
	if opt.mail && cfg.SMTPAddr == "" {
		return refusal("no mail server is configured (MATURA_SMTP_ADDR): leave out --mail to get a password for the " +
			"first sign-in instead")
	}
	kc, err := keycloakClient(cfg)
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := checkRuntimeRole(ctx, cfg, pool, "MATURA_DATABASE_URL", log); err != nil {
		return err
	}
	st := store.New(pool)
	st.SetDatabaseLimits(cfg.DBStatementTimeout, cfg.DBLockTimeout)
	if err := st.CheckSchema(ctx); err != nil {
		return fmt.Errorf("%w (run `maturad migrate` first)", err)
	}
	o := operators{cfg: cfg, kc: kc, st: st, out: out}
	if words[0] == "remove" {
		return o.remove(ctx, email)
	}
	return o.add(ctx, email, opt)
}

type operators struct {
	cfg config.Config
	kc  *keycloak.Client
	st  *store.Store
	out io.Writer
}

func (o operators) add(ctx context.Context, email string, opt operatorOptions) error {
	account, err := o.kc.AccountByEmail(ctx, email)
	switch {
	case err == nil && !opt.existing:
		return refusef("%s already has an account: add --existing to make that person an operator", email)
	case err == nil:
		return o.addExisting(ctx, email, account)
	case !errors.Is(err, keycloak.ErrNotFound):
		return err
	case opt.existing:
		return refusef("%s has no account: check the address, or leave out --existing to make one", email)
	}
	return o.addNew(ctx, email, opt)
}

func (o operators) addExisting(ctx context.Context, email string, account keycloak.Account) error {
	if !account.Enabled {
		return refusef("the account of %s is disabled: enable it first", email)
	}
	if !account.EmailVerified { // anyone may have registered with the address
		return refusef("the account of %s has not confirmed its email address: the person signs in and confirms it first",
			email)
	}
	if held, err := o.kc.HasRealmRole(ctx, account.ID, o.cfg.OperatorRole); err != nil {
		return err
	} else if held {
		return o.say("%s is already an operator. Nothing changed.\n", email)
	}
	err := o.giveRole(ctx, account.ID)
	if err == nil {
		err = o.record(ctx, "operator.added", account.ID, email, false, false)
	}
	if err != nil {
		return o.undo(ctx, err, email, func(ctx context.Context) error {
			err := o.kc.RemoveRealmRole(ctx, account.ID, o.cfg.OperatorRole)
			if errors.Is(err, keycloak.ErrNotFound) { // it never got the role
				return nil
			}
			return err
		})
	}
	return o.say("%s already had an account and is an operator now. Its password did not change.\n"+
		"  Sign in at   %s\n  A second factor is asked for at the next sign-in.\n", email, o.portal())
}

func (o operators) addNew(ctx context.Context, email string, opt operatorOptions) error {
	account := keycloak.Account{Username: email, Email: email, EmailVerified: true, Enabled: true}
	first, last, _ := strings.Cut(strings.TrimSpace(opt.name), " ")
	account.FirstName, account.LastName = first, strings.TrimSpace(last)
	var password string
	if !opt.mail {
		var err error
		if password, err = firstPassword(); err != nil {
			return err
		}
		account.RequiredActions = []string{"UPDATE_PASSWORD"}
		account.Credentials = []keycloak.PasswordCredential{{Type: "password", Value: password, Temporary: true}}
	}
	id, err := o.kc.CreateAccount(ctx, account)
	if errors.Is(err, keycloak.ErrConflict) {
		return refusef("another account in Keycloak has the user name or address %s: change or remove it there first", email)
	} else if err != nil {
		return err
	}
	err = o.giveRole(ctx, id)
	if err == nil && opt.mail {
		if err = o.kc.ExecuteActionsEmail(ctx, id, []string{"UPDATE_PASSWORD"}); err != nil {
			err = fmt.Errorf("the sign-in server could not send the message: %w; check the realm's mail settings, or leave out --mail",
				err)
		}
	}
	if err == nil {
		err = o.record(ctx, "operator.added", id, email, true, opt.mail)
	}
	if err != nil { // without the account, the command can simply be run again
		return o.undo(ctx, err, email, func(ctx context.Context) error {
			user, err := uuid.Parse(id)
			if err != nil {
				return err
			}
			return o.kc.DeleteUser(ctx, user)
		})
	}
	if opt.mail {
		return o.say("%s is an operator now.\n  A message with a link to set the password went to %s.\n"+
			"  Then sign in at   %s\n  You will be asked to set up a second factor.\n", email, email, o.portal())
	}
	return o.say("%s is an operator now.\n  Sign in at   %s\n"+
		"  Password     %s   for the first sign-in only; you then choose your own\n"+
		"  You will be asked to set up a second factor.\nThis password is not shown again.\n", email, o.portal(), password)
}

func (o operators) remove(ctx context.Context, email string) error {
	account, err := o.kc.AccountByEmail(ctx, email)
	if errors.Is(err, keycloak.ErrNotFound) {
		return refusef("%s has no account: check the address", email)
	} else if err != nil {
		return err
	}
	role := o.cfg.OperatorRole
	if held, err := o.kc.HasRealmRole(ctx, account.ID, role); err != nil {
		return err
	} else if !held {
		return o.say("%s is not an operator. Nothing changed.\n", email)
	}
	err = o.kc.RemoveRealmRole(ctx, account.ID, role)
	if errors.Is(err, keycloak.ErrNotFound) {
		return refusef("%s holds the role %s through a group or another role: take it away in Keycloak", email, role)
	} else if err != nil {
		return roleError(err)
	}
	if err := o.record(ctx, "operator.removed", account.ID, email, false, false); err != nil {
		return fmt.Errorf("%s lost the role %s, but the audit log could not record it: %w", email, role, err)
	}
	if held, err := o.kc.HasRealmRole(ctx, account.ID, role); err != nil {
		return fmt.Errorf("%s lost the role %s, but it could not be checked whether a group still gives it: %w", email,
			role, err)
	} else if held {
		return fmt.Errorf("%s is still an operator: a group or another role gives %s too; take it away in Keycloak",
			email, role)
	}
	return o.say("%s is no longer an operator. The account stays.\n"+
		"  A session that is open now keeps operator access for up to %s.\n"+
		"  Operator tokens this person made keep working until you revoke them (matura token list).\n", email,
		o.cfg.MaxTokenLifetime)
}

func (o operators) giveRole(ctx context.Context, userID string) error {
	return roleError(o.kc.AddRealmRole(ctx, userID, o.cfg.OperatorRole))
}

// roleError adds the fix to Keycloak's refusal of a role change.
func roleError(err error) error {
	if errors.Is(err, keycloak.ErrForbidden) || errors.Is(err, keycloak.ErrNotFound) {
		return fmt.Errorf("the sign-in server refused the role change: %w; run keycloak/update_realm.py --apply, then try again", err)
	}
	return err
}

// settleTime bounds what must still happen when the command is interrupted: recording a change, or undoing it.
const settleTime = 20 * time.Second

func (o operators) record(ctx context.Context, action, userID, email string, newAccount, mailed bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTime)
	defer cancel()
	return o.st.RecordAudit(store.WithActor(ctx, store.Actor{Kind: "system"}), store.Scope{Operator: true}, uuid.Nil,
		action, "users/"+userID, map[string]any{"email": email, "by": "maturad operator", "new_account": newAccount,
			"mail": mailed})
}

// undo takes back what add did before it failed with cause, so that nobody holds the role without a record of it.
func (o operators) undo(ctx context.Context, cause error, email string, back func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTime)
	defer cancel()
	if err := back(ctx); err != nil {
		return fmt.Errorf("%w; undoing it failed too (%w): check the account of %s and its role %s in Keycloak", cause,
			err, email, o.cfg.OperatorRole)
	}
	return cause
}

func (o operators) portal() string { return strings.TrimRight(o.cfg.PublicURL, "/") + "/portal/" }

func (o operators) say(format string, a ...any) error {
	_, err := fmt.Fprintf(o.out, format, a...)
	return err
}

// firstPassword is 16 random letters and digits, without those that look alike.
func firstPassword() (string, error) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	out := make([]byte, 16)
	for i := range out {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		out[i] = alphabet[n.Int64()]
	}
	return string(out), nil
}
