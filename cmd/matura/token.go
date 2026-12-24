// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"
)

// matura token: operator tokens (docs/guide/kubernetes.md, "Scripts and CI"), made and revoked from an operator's own
// sign-in. A new token goes into a file, never to the output.

const tokenUsage = `usage: matura token <command> [flags]

commands:
  create   make an operator token for a job: --name, --scope (repeatable), --token-file FILE
  list     the operator tokens, without the tokens themselves
  revoke   end one: matura token revoke ID

Operator tokens are made from your own sign-in (matura login), never from another token. The new token is written to
--token-file, which only you can read, and is not printed: put it in your CI's secret store and delete the file.

Run 'matura token <command> -h' for its flags.
`

type operatorToken struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Scopes     []string   `json:"scopes"`
	Secret     string     `json:"secret,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

func (t operatorToken) state(now time.Time) string {
	switch {
	case t.RevokedAt != nil:
		return "revoked"
	case !now.Before(t.ExpiresAt):
		return "expired"
	}
	return "live"
}

const operatorTokensPath = "/admin/v1/operator-tokens"

func tokenCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, tokenUsage)
		return 2
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, tokenUsage)
		return 0
	case "create", "list", "revoke":
	default:
		fmt.Fprintf(stderr, "matura token: unknown command %q\n\n%s", args[0], tokenUsage)
		return 2
	}
	command := args[0]
	fs := flag.NewFlagSet("matura token "+command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := urlFlag(fs)
	timeout := fs.Duration("timeout", 2*time.Minute, "how long to wait for maturad")
	var asJSON bool
	var name, file string
	var lifetime time.Duration
	var scopes []string
	if command != "revoke" {
		fs.BoolVar(&asJSON, "json", false, "print JSON, without the token itself")
	}
	if command == "create" {
		fs.StringVar(&name, "name", "", "what the token is for")
		fs.Func("scope", "what it may do, such as readiness:read (repeatable, or separated by commas)", func(s string) error {
			for _, one := range strings.Split(s, ",") {
				if one = strings.TrimSpace(one); one != "" {
					scopes = append(scopes, one)
				}
			}
			return nil
		})
		fs.DurationVar(&lifetime, "expires-in", 0, "how long it lives, such as 720h (default and most: 90 days)")
		fs.StringVar(&file, "token-file", "", "the new file to write the token to")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return parseStatus(err)
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "matura token %s: %v\n", command, err)
		if errors.As(err, new(refusal)) {
			return 1
		}
		return 2
	}
	if want := map[string]int{"revoke": 1}[command]; fs.NArg() != want {
		if want == 1 {
			return fail(errors.New("give the token's id (matura token list)"))
		}
		return fail(fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	if command == "create" && (name == "" || len(scopes) == 0 || file == "") {
		return fail(errors.New("--name, --scope and --token-file are required"))
	}
	api, err := newAPIClient(*base)
	if err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	switch command {
	case "list":
		err = listTokens(ctx, api, asJSON, stdout)
	case "revoke":
		if err = revokeToken(ctx, api, fs.Arg(0)); err == nil {
			fmt.Fprintf(stdout, "revoked %s\n", fs.Arg(0))
		}
	case "create":
		body := map[string]any{"name": name, "scopes": scopes}
		if lifetime != 0 {
			body["expires_at"] = time.Now().Add(lifetime).UTC()
		}
		err = createToken(ctx, api, body, file, asJSON, stdout)
	}
	if err != nil {
		return fail(refused(err))
	}
	return 0
}

func listTokens(ctx context.Context, api *apiClient, asJSON bool, stdout io.Writer) error {
	_, raw, err := api.do(ctx, http.MethodGet, operatorTokensPath, nil)
	if err != nil {
		return err
	}
	var list struct {
		Items []operatorToken `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("reading the answer: %w", err)
	}
	if asJSON {
		writeIndented(stdout, list)
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSTATE\tEXPIRES\tLAST USED\tSCOPES")
	for _, t := range list.Items {
		used := "never"
		if t.LastUsedAt != nil {
			used = t.LastUsedAt.Format(time.DateOnly)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, printable(t.Name), t.state(time.Now()),
			t.ExpiresAt.Format(time.DateOnly), used, strings.Join(t.Scopes, ","))
	}
	return tw.Flush()
}

func revokeToken(ctx context.Context, api *apiClient, id string) error {
	_, _, err := api.do(ctx, http.MethodDelete, operatorTokensPath+"/"+url.PathEscape(id), nil)
	return err
}

// createToken makes the token and writes it to file, which is made first: a token that could not be kept is not made.
func createToken(ctx context.Context, api *apiClient, body map[string]any, file string, asJSON bool, stdout io.Writer) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s exists: name a new file", file)
	}
	if err != nil {
		return err
	}
	b, _ := json.Marshal(body)
	var made operatorToken
	_, raw, err := api.do(ctx, http.MethodPost, operatorTokensPath, b)
	if err == nil && (json.Unmarshal(raw, &made) != nil || made.Secret == "") {
		err = errors.New("the answer holds no token: look for it with matura token list, and revoke it")
	}
	if err != nil {
		return errors.Join(err, f.Close(), os.Remove(file))
	}
	_, err = io.WriteString(f, made.Secret+"\n")
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(file)
		if gone := revokeToken(ctx, api, made.ID); gone != nil {
			return fmt.Errorf("the token %s was made and could not be written: %w; revoke it (%w)", made.ID, err, gone)
		}
		return fmt.Errorf("the token could not be written, and was revoked: %w", err)
	}
	made.Secret = ""
	if asJSON {
		writeIndented(stdout, made)
		return nil
	}
	fmt.Fprintf(stdout, "made the operator token %s (%s), which works until %s; it is in %s\n", made.ID,
		printable(made.Name), made.ExpiresAt.Format(time.DateOnly), file)
	return nil
}
