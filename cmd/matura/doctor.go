// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/version"
)

// matura doctor: why does a command not work? It looks at what stands between this computer and an operator's request,
// in the order a request meets it, and says how to put right what is wrong. It changes nothing.

const doctorUsage = `usage: matura doctor [flags]

Checks that this computer can work with an installation as an operator: the address, the clocks, how the installation
signs people in, your sign-in or token, the operator role, the second factor, and the versions. Each problem comes with
its fix. It changes nothing, but renews a sign-in of matura login that is about to expire.

Exit status: 0 nothing failed (warnings aside), 1 something did, 2 wrong flags.

flags:
`

// diagnosis is one line of the doctor's.
type diagnosis struct {
	Check  string `json:"check"`
	Status string `json:"status"` // ok, warn, fail, or skipped when an earlier line is in the way
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

const (
	healthy  = "ok"
	doubtful = "warn"
	broken   = "fail"
	skipped  = "skipped"
)

// maxSkew is the difference between two clocks maturad forgives a token (its leeway).
const maxSkew = 30 * time.Second

func doctorCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := urlFlag(fs)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	fs.Usage = func() {
		fmt.Fprint(stderr, doctorUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return parseStatus(err)
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "matura doctor: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*callTimeout)
	defer cancel()
	lines := examine(ctx, strings.TrimRight(*base, "/"))
	ok := true
	for _, l := range lines {
		ok = ok && l.Status != broken
	}
	if *asJSON {
		writeIndented(stdout, struct {
			URL    string      `json:"url"`
			OK     bool        `json:"ok"`
			Checks []diagnosis `json:"checks"`
		}{*base, ok, lines})
	} else {
		for _, l := range lines {
			fmt.Fprintf(stdout, "%-7s  %-13s  %s\n", l.Status, l.Check, l.Detail)
			if l.Fix != "" {
				fmt.Fprintf(stdout, "%24s fix: %s\n", "", l.Fix)
			}
		}
	}
	if !ok {
		return 1
	}
	return 0
}

// examine makes the checks. One that cannot be made because an earlier one failed is skipped.
func examine(ctx context.Context, base string) []diagnosis {
	var out []diagnosis
	say := func(check, status, detail, fix string) {
		out = append(out, diagnosis{check, status, printable(detail), fix})
	}
	skip := func(checks ...string) []diagnosis {
		for _, c := range checks {
			say(c, skipped, "not looked at: see above", "")
		}
		return out
	}

	answered, date, sent, err := askReady(ctx, base)
	switch {
	case !answered:
		say("address", broken, fmt.Sprintf("no answer from maturad at %s: %v", base, err),
			"set MATURA_URL (or --url) to maturad's address, and check the network and the certificate")
		return skip("clock", "mode", "sign-in", "operator", "second factor", "version")
	case err != nil:
		say("address", broken, fmt.Sprintf("%s: %v", base, err),
			"check that the address is maturad's, and maturad's log for what it waits for")
	case checkSafeAddress("maturad", base) != nil:
		say("address", doubtful, "maturad answers at "+base+", without TLS: tokens cross the network in the clear", "use its https address")
	default:
		say("address", healthy, "maturad answers at "+base, "")
	}

	// the answer's date has whole seconds, and was written some time after the request was sent
	received := time.Now()
	switch skew := skewOf(date, sent, received); {
	case date.IsZero():
		say("clock", doubtful, "the answer has no date to compare with", "")
	case skew > maxSkew:
		say("clock", broken, fmt.Sprintf("this computer's clock and the server's differ by %s, and tokens work within %s",
			skew.Round(time.Second), maxSkew), "set both clocks by a time server (NTP)")
	default:
		say("clock", healthy, "this computer and the server agree on the time", "")
	}

	conf, err := readConfig(ctx, base)
	u, _ := url.Parse(base)
	switch {
	case err != nil:
		say("mode", broken, err.Error(), "check that the address is maturad's own, and not a page in front of it")
	case conf.Auth == "dev" && u != nil && !loopback(u.Hostname()):
		say("mode", doubtful, "development mode: anyone who reaches this maturad is whoever they say",
			"set MATURA_AUTH=oidc wherever others can reach it")
	case conf.Auth == "dev":
		say("mode", healthy, "development mode: it believes MATURA_DEV_USER and has no sign-in", "")
	default:
		say("mode", healthy, "people sign in at "+conf.Issuer, "")
	}
	return examineSignIn(ctx, base, conf.Auth == "dev", say, skip)
}

// examineSignIn looks at who the commands of matura are to this maturad.
func examineSignIn(ctx context.Context, base string, dev bool, say func(check, status, detail, fix string),
	skip func(...string) []diagnosis) []diagnosis {
	signIn := "run `matura login`"
	if dev {
		signIn = "set MATURA_DEV_USER to any UUID"
	}
	rest := []string{"operator", "second factor", "version"}
	api, err := newAPIClient(base)
	switch {
	case err != nil:
		say("sign-in", broken, err.Error(), signIn)
		return skip(rest...)
	case api.creds.none():
		say("sign-in", broken, "you are not signed in, and neither MATURA_TOKEN nor MATURA_DEV_USER is set", signIn)
		return skip(rest...)
	case api.creds.devUser != "" && !dev:
		say("sign-in", broken, "MATURA_DEV_USER is set, and this installation is not in development mode",
			"unset MATURA_DEV_USER and "+signIn)
		return skip(rest...)
	}
	how := "matura login"
	switch {
	case api.creds.token != "":
		how = "MATURA_TOKEN"
	case api.creds.devUser != "":
		how = "MATURA_DEV_USER"
	}
	if strings.HasPrefix(api.creds.token, store.OperatorTokenPrefix) {
		return examineOperatorToken(ctx, api, say, skip)
	}
	who, err := whoAmI(ctx, api)
	if err != nil {
		say("sign-in", broken, how+": "+err.Error(), signIn)
		return skip(rest...)
	}
	say("sign-in", healthy, fmt.Sprintf("%s, by %s", cmp.Or(who.User.Email, "a person without an address"), how), "")
	switch {
	case who.NeedsSecondFactor:
		say("operator", healthy, "the account holds the operator role", "")
		say("second factor", broken, "the sign-in shows no second factor, so maturad gives it no operator access",
			"sign in again with your second factor (`matura login` asks for it)")
		return skip("version")
	case !who.Operator:
		say("operator", broken, "the account is not an operator of this installation",
			"an administrator of Keycloak gives the account the operator role (matura-operator, unless MATURA_OPERATOR_ROLE "+
				"names another); then sign in again")
		return skip("second factor", "version")
	}
	say("operator", healthy, "the account is an operator", "")
	token := api.creds.token
	if api.creds.login != nil {
		token = api.creds.login.AccessToken
	}
	switch {
	case api.creds.devUser != "":
		say("second factor", healthy, "development mode asks for none", "")
	case tokenLevel(token) >= 2:
		say("second factor", healthy, "the sign-in had one", "")
	default:
		say("second factor", doubtful, "the sign-in shows none, and this installation does not ask operators for one",
			"set MATURA_OPERATOR_SECOND_FACTOR=required")
	}
	return examineVersion(ctx, api, say, skip)
}

// examineOperatorToken looks at an operator token (mop_...), which is nobody's sign-in: maturad knows it, or does not.
func examineOperatorToken(ctx context.Context, api *apiClient, say func(check, status, detail, fix string),
	skip func(...string) []diagnosis) []diagnosis {
	_, _, err := api.do(ctx, http.MethodGet, "/admin/v1/stats", nil)
	var e *apiError
	if err != nil && !(errors.As(err, &e) && e.Type == "operator-token-scope") {
		say("sign-in", broken, "MATURA_TOKEN: "+err.Error(), "make another operator token (`matura token create`)")
		return skip("operator", "second factor", "version")
	}
	say("sign-in", healthy, "MATURA_TOKEN is an operator token maturad knows", "")
	say("operator", healthy, "an operator token does what its scopes say", "")
	say("second factor", healthy, "it was asked of the operator who made the token", "")
	return examineVersion(ctx, api, say, skip)
}

func examineVersion(ctx context.Context, api *apiClient, say func(check, status, detail, fix string),
	skip func(...string) []diagnosis) []diagnosis {
	_, raw, err := api.do(ctx, http.MethodGet, "/admin/v1/stats", nil)
	var e *apiError
	var stats struct {
		Version string `json:"version"`
	}
	mine := version.Get().Version
	switch {
	case errors.As(err, &e) && e.Type == "operator-token-scope":
		say("version", skipped, "the operator token may not ask (scope readiness:read)", "")
	case err != nil:
		say("version", broken, err.Error(), "check maturad's log")
	case json.Unmarshal(raw, &stats) != nil || stats.Version == "":
		say("version", doubtful, "maturad does not say its version, so it is older than this matura ("+mine+")",
			"use the matura of maturad's release")
	case stats.Version != mine:
		say("version", doubtful, "maturad is "+stats.Version+" and this matura is "+mine, "use the matura of maturad's release")
	default:
		say("version", healthy, "maturad and this matura are both "+mine, "")
	}
	return skip()
}

// askReady asks whether maturad is ready: whether anything answered, the date of the answer (zero when it had none), when
// the request was sent, and what is wrong.
func askReady(ctx context.Context, base string) (answered bool, date, sent time.Time, err error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz/ready", nil)
	if err != nil {
		return false, date, sent, err
	}
	sent = time.Now()
	res, err := noRedirects.Do(req)
	if err != nil {
		return false, date, sent, err
	}
	defer res.Body.Close()
	date, _ = http.ParseTime(res.Header.Get("Date")) // zero when it cannot be read
	if res.StatusCode/100 != 2 {
		err = fmt.Errorf("asked whether maturad is ready, it answered %s", res.Status)
	}
	return true, date, sent, err
}

// skewOf is how far the server's date lies outside the time between the request and its answer.
func skewOf(date, sent, received time.Time) time.Duration {
	switch {
	case date.Before(sent.Add(-time.Second)): // cut to whole seconds
		return sent.Sub(date)
	case date.After(received):
		return date.Sub(received)
	}
	return 0
}

// tokenLevel reads the level of authentication from an access token without verifying it: maturad does that.
func tokenLevel(token string) int {
	var claims struct {
		ACR string `json:"acr"`
	}
	level := 0
	if parts := strings.Split(token, "."); len(parts) == 3 {
		if payload, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil && json.Unmarshal(payload, &claims) == nil {
			_, _ = fmt.Sscanf(claims.ACR, "%d", &level)
		}
	}
	return level
}
