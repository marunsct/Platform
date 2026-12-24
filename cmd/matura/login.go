// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/marunsct/Platform/internal/store"
)

// matura login and logout: an operator's own sign-in for the commands of matura. It is OAuth for native apps (RFC 8252):
// the browser signs in at the installation's Keycloak with the realm's public client matura-cli (authorisation code with
// PKCE) and comes back to a port of this computer that is open for that one answer. The tokens are kept in a file only
// their owner can read, are renewed when they are about to expire, and are never printed.

const loginCommandUsage = `usage: matura login [flags]

Signs you in to an installation in your browser, with your second factor, and keeps the sign-in for the commands of
matura on this computer. It is renewed as you use it and ends some time after you stop, as a browser's does.
MATURA_TOKEN and MATURA_DEV_USER, when they are set, are used instead of it.

On a computer without a browser: --no-browser prints the address to open. The browser must reach the port this command
listens on, on 127.0.0.1: from another computer, choose it with --port and forward it (ssh -L 8765:127.0.0.1:8765 ...).

Exit status: 0 signed in, 1 the sign-in was refused or not finished, 2 anything else.

flags:
`

const logoutUsage = `usage: matura logout [flags]

Ends the sign-in of matura login for an installation and removes it from this computer. A portal that is open in the
browser stays signed in.

flags:
`

// login is a sign-in as it is kept.
type login struct {
	Format        int       `json:"matura_login"`
	URL           string    `json:"url"` // the maturad it is for: its tokens go nowhere else
	Issuer        string    `json:"issuer"`
	ClientID      string    `json:"client_id"`
	TokenEndpoint string    `json:"token_endpoint"`
	Revocation    string    `json:"revocation_endpoint,omitempty"`
	AccessToken   string    `json:"access_token"`
	RefreshToken  string    `json:"refresh_token,omitempty"`
	ExpiresAt     time.Time `json:"expires_at"`

	path string
}

const loginFormat = 1

// loginPath is the file that keeps the sign-in for the maturad at base: matura/<host>.json in the user's
// configuration directory.
func loginPath(base string) (string, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Host == "" {
		return "", errors.New("the address of maturad is not a URL (--url, MATURA_URL)")
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '_'
	}, strings.ToLower(u.Host+u.Path))
	return filepath.Join(dir, "matura", name+".json"), nil
}

// keptLogin is the sign-in kept for the maturad at base, nil when there is none.
func keptLogin(base string) (*login, error) {
	path, err := loginPath(base)
	if err != nil {
		return nil, nil // nowhere to keep one, or no maturad to ask, which the request will say
	}
	if err := checkPrivate(path); err != nil {
		return nil, err
	}
	l, err := readLogin(path)
	if err != nil || l == nil || l.URL != strings.TrimRight(base, "/") {
		return nil, err
	}
	return l, nil
}

// readLogin reads a kept sign-in, nil when there is none.
func readLogin(path string) (*login, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	l := &login{path: path}
	if json.Unmarshal(raw, l) != nil || l.Format != loginFormat {
		return nil, fmt.Errorf("%s is not a sign-in this matura can read: run `matura login` again", path)
	}
	return l, nil
}

// checkPrivate refuses a file that others can read or change. Windows keeps the directory to its user instead.
func checkPrivate(path string) error {
	info, err := os.Stat(path)
	if err != nil || runtime.GOOS == "windows" || info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	return fmt.Errorf("%s can be read by others (mode %04o), so it is not used: run `matura logout`, then `matura login`",
		path, info.Mode().Perm())
}

func (l *login) save() error {
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(l.path, append(raw, '\n'))
}

// errLoginEnded is a sign-in that cannot be renewed any more.
var errLoginEnded = signedOutError{"your sign-in has ended: run `matura login` again"}

// token is an access token that still works for a while, renewed when it is about to expire. Keycloak takes each
// refresh token once, so commands that run at the same time take turns and use what the first one got.
func (l *login) token(ctx context.Context) (string, error) {
	if time.Until(l.ExpiresAt) > expiryMargin {
		return l.AccessToken, nil
	}
	unlock, err := lockLogin(ctx, l.path)
	if err != nil {
		return "", err
	}
	defer unlock()
	now, err := readLogin(l.path)
	if err != nil {
		return "", err
	}
	if now == nil || now.URL != l.URL { // signed out meanwhile
		return "", errLoginEnded
	}
	*l = *now
	if time.Until(l.ExpiresAt) > expiryMargin {
		return l.AccessToken, nil
	}
	if l.RefreshToken == "" {
		return "", errLoginEnded
	}
	t, err := askToken(ctx, l.TokenEndpoint, url.Values{"grant_type": {"refresh_token"}, "client_id": {l.ClientID},
		"refresh_token": {l.RefreshToken}})
	var refusedBy *oauthError
	if errors.As(err, &refusedBy) && refusedBy.Code == "invalid_grant" {
		_ = os.Remove(l.path)
		return "", errLoginEnded
	}
	if err != nil {
		return "", fmt.Errorf("renewing your sign-in: %w", err)
	}
	l.take(t)
	if err := l.save(); err != nil {
		return "", fmt.Errorf("keeping your renewed sign-in: %w", err)
	}
	return l.AccessToken, nil
}

func (l *login) take(t tokenAnswer) {
	l.AccessToken = t.AccessToken
	if t.RefreshToken != "" {
		l.RefreshToken = t.RefreshToken
	}
	l.ExpiresAt = time.Now().Add(time.Duration(t.ExpiresIn * float64(time.Second))).UTC()
}

// revoke ends the sign-in at Keycloak (RFC 7009): the refresh token works no more. Other
// clients the browser is signed in to, such as the portal, go on.
func (l *login) revoke(ctx context.Context) error {
	if l.Revocation == "" || l.RefreshToken == "" {
		return nil
	}
	_, err := postForm(ctx, l.Revocation, url.Values{"client_id": {l.ClientID}, "token": {l.RefreshToken},
		"token_type_hint": {"refresh_token"}})
	return err
}

// staleLock is when a lock is taken to be left by a command that was killed: longer than any renewal takes.
const staleLock = 2 * callTimeout

// lockLogin waits for its turn to change the sign-in at path.
func lockLogin(ctx context.Context, path string) (unlock func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, staleLock+callTimeout)
	defer cancel()
	lock := path + ".lock"
	for {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(lock) }, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if info, err := os.Stat(lock); err == nil && time.Since(info.ModTime()) > staleLock {
			_ = os.Remove(lock)
			continue
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("another matura is renewing the sign-in; if none is running, delete %s", lock)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// ---- the sign-in server ----

// oauthError is a refusal of the sign-in server's, as OAuth names them.
type oauthError struct{ Code, Description string }

func (e *oauthError) Error() string {
	msg := "the sign-in server refused: " + printable(e.Code)
	if e.Description != "" {
		msg += " (" + printable(e.Description) + ")"
	}
	return msg
}

// printable makes a text from elsewhere fit for one line of a terminal.
func printable(s string) string {
	s = strings.Map(func(r rune) rune {
		if strconv.IsPrint(r) {
			return r
		}
		return ' '
	}, s)
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}

type tokenAnswer struct {
	AccessToken  string  `json:"access_token"`
	RefreshToken string  `json:"refresh_token"`
	ExpiresIn    float64 `json:"expires_in"`
}

func askToken(ctx context.Context, endpoint string, form url.Values) (tokenAnswer, error) {
	var t tokenAnswer
	raw, err := postForm(ctx, endpoint, form)
	if err != nil {
		return t, err
	}
	if json.Unmarshal(raw, &t) != nil || t.AccessToken == "" {
		return t, errors.New("the sign-in server's answer holds no token")
	}
	return t, nil
}

// postForm posts to an endpoint of the sign-in server. What is sent and what comes back hold secrets: an error repeats
// neither, but for the server's own error code and description, with anything that was sent taken out.
func postForm(ctx context.Context, endpoint string, form url.Values) ([]byte, error) {
	if err := checkSafeAddress("the sign-in server", endpoint); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := noRedirects.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusOK {
		return raw, nil
	}
	var p struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Error == "" {
		return nil, fmt.Errorf("the sign-in server answered %s", res.Status)
	}
	for _, secret := range []string{"code", "code_verifier", "refresh_token", "token"} {
		if v := form.Get(secret); v != "" {
			p.Error = strings.ReplaceAll(p.Error, v, "[secret]")
			p.Description = strings.ReplaceAll(p.Description, v, "[secret]")
		}
	}
	return nil, &oauthError{Code: p.Error, Description: p.Description}
}

// signInServer is where an installation signs people in.
type signInServer struct {
	Issuer        string `json:"issuer"`
	Authorization string `json:"authorization_endpoint"`
	Token         string `json:"token_endpoint"`
	Revocation    string `json:"revocation_endpoint"`
}

// getPublic reads a public JSON document.
func getPublic(ctx context.Context, address string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	res, err := noRedirects.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", address, res.Status)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(into); err != nil {
		return fmt.Errorf("%s did not answer with JSON", address)
	}
	return nil
}

// installationConfig is what maturad tells anyone about signing in (GET /portal/config.json).
type installationConfig struct {
	Auth   string `json:"auth"` // oidc or dev
	Issuer string `json:"issuer"`
}

func readConfig(ctx context.Context, base string) (installationConfig, error) {
	var c installationConfig
	err := getPublic(ctx, strings.TrimRight(base, "/")+"/portal/config.json", &c)
	return c, err
}

func findSignInServer(ctx context.Context, base string) (signInServer, error) {
	var s signInServer
	if err := checkSafeAddress("maturad", base); err != nil {
		return s, err
	}
	conf, err := readConfig(ctx, base)
	if err != nil {
		return s, err
	}
	if conf.Auth == "dev" {
		return s, errors.New("this is a development installation without sign-in: set MATURA_DEV_USER to any UUID instead")
	}
	if err := checkSafeAddress("the sign-in server", conf.Issuer); err != nil {
		return s, err
	}
	issuer := strings.TrimRight(conf.Issuer, "/")
	if err := getPublic(ctx, issuer+"/.well-known/openid-configuration", &s); err != nil {
		return s, err
	}
	if strings.TrimRight(s.Issuer, "/") != issuer {
		return s, fmt.Errorf("the sign-in server says it is %s, and maturad says %s", printable(s.Issuer), printable(issuer))
	}
	for _, address := range []string{s.Authorization, s.Token} {
		if err := checkSafeAddress("the sign-in server", address); err != nil {
			return s, err
		}
	}
	return s, nil
}

func randomText() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b)
}

// donePage is what the browser shows when it comes back. It says nothing of what came: the terminal does.
const donePage = `<!doctype html><html lang="en"><meta charset="utf-8"><title>matura login</title>
<p>%s</p></html>
`

// callback answers the browser that comes back from the sign-in with this state, once, and hands on what it brought.
// Anything else that calls the port is turned away and changes nothing.
func callback(state, issuer string, got chan<- signInResult) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		q := r.URL.Query()
		iss := q.Get("iss") // RFC 9207: the server that answers says who it is
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 ||
			iss != "" && strings.TrimRight(iss, "/") != strings.TrimRight(issuer, "/") {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, donePage, "This is not the sign-in matura is waiting for.")
			return
		}
		res := signInResult{code: q.Get("code")}
		if res.code == "" {
			res.err = &oauthError{Code: q.Get("error"), Description: q.Get("error_description")}
		}
		select {
		case got <- res:
		default: // a second answer
		}
		fmt.Fprintf(w, donePage, "Go back to the terminal: it says whether you are signed in. You can close this page.")
	})
	return mux
}

// errNobody is a wait for the browser that ended without an answer.
var errNobody = errors.New("nobody signed in")

type signInResult struct {
	code string
	err  error
}

// openBrowser opens an address with the desktop's browser. The address holds no token and no secret.
var openBrowser = func(address string) error {
	name, args := "xdg-open", []string{address}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", address}
	}
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func loginCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := urlFlag(fs)
	noBrowser := fs.Bool("no-browser", false, "print the address to open, and open nothing")
	port := fs.Int("port", 0, "the port of 127.0.0.1 the browser comes back to (default: a free one)")
	timeout := fs.Duration("timeout", 5*time.Minute, "how long to wait for you to sign in")
	fs.Usage = func() {
		fmt.Fprint(stderr, loginCommandUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return parseStatus(err)
	}
	fail := func(status int, err error) int {
		fmt.Fprintln(stderr, "matura login:", err)
		return status
	}
	if fs.NArg() > 0 {
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	path, err := loginPath(*base)
	if err != nil {
		return fail(2, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	server, err := findSignInServer(ctx, *base)
	if err != nil {
		return fail(2, err)
	}
	l := &login{Format: loginFormat, URL: strings.TrimRight(*base, "/"), Issuer: server.Issuer,
		ClientID: store.CLIClientID, TokenEndpoint: server.Token, Revocation: server.Revocation, path: path}
	t, err := l.signIn(ctx, server, *port, !*noBrowser, stderr)
	if err != nil {
		if errors.Is(err, errNobody) {
			err = fmt.Errorf("nobody signed in within %s. If the page said \"Client not found\", the realm has no client "+
				"%s yet: an administrator of Keycloak runs keycloak/update_realm.py --apply once", *timeout, l.ClientID)
		}
		return fail(1, err)
	}
	l.take(t)
	// kept only once maturad takes it
	who, err := whoAmI(ctx, &apiClient{base: l.URL, creds: credentials{token: l.AccessToken}})
	if err != nil {
		_ = l.revoke(ctx)
		return fail(1, fmt.Errorf("you signed in, and maturad does not take it: %w", err))
	}
	if err := l.save(); err != nil {
		_ = l.revoke(ctx)
		return fail(2, fmt.Errorf("the sign-in cannot be kept: %w", err))
	}
	fmt.Fprintf(stdout, "signed in to %s as %s\n", l.URL, printable(who.User.Email))
	switch {
	case who.NeedsSecondFactor:
		fmt.Fprintln(stderr, "matura login: operators need a second factor and this sign-in shows none: the realm's sign-in "+
			"flows may be out of date (keycloak/update_realm.py)")
	case !who.Operator:
		fmt.Fprintln(stderr, "matura login: this account is not an operator of the installation, and most commands need one")
	}
	for _, v := range []string{"MATURA_TOKEN", "MATURA_DEV_USER"} {
		if os.Getenv(v) != "" {
			fmt.Fprintf(stderr, "matura login: %s is set, and is used instead of this sign-in until you unset it\n", v)
			break
		}
	}
	return 0
}

// signIn has the person sign in in a browser and exchanges the code it brings back for tokens.
func (l *login) signIn(ctx context.Context, server signInServer, port int, browser bool, stderr io.Writer) (tokenAnswer, error) {
	var none tokenAnswer
	// the address, not the name localhost, which another interface could answer to (RFC 8252 §8.3)
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return none, err
	}
	redirect := "http://" + ln.Addr().String() + "/callback"
	state, verifier := randomText(), randomText()
	got := make(chan signInResult, 1)
	srv := &http.Server{Handler: callback(state, server.Issuer, got), ReadHeaderTimeout: 10 * time.Second,
		ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		// the page that is being sent to the browser goes out first
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if srv.Shutdown(stop) != nil {
			_ = srv.Close()
		}
	}()

	challenge := sha256.Sum256([]byte(verifier))
	at, err := url.Parse(server.Authorization)
	if err != nil {
		return none, err
	}
	q := at.Query()
	for k, v := range map[string]string{"response_type": "code", "client_id": l.ClientID, "redirect_uri": redirect,
		"scope": "openid", "state": state, "code_challenge": base64.RawURLEncoding.EncodeToString(challenge[:]),
		"code_challenge_method": "S256", "acr_values": "2"} { // 2: with a second factor, as operators need
		q.Set(k, v)
	}
	at.RawQuery = q.Encode()
	fmt.Fprintf(stderr, "Sign in at this address:\n\n  %s\n\n", at)
	if browser {
		if err := openBrowser(at.String()); err != nil {
			fmt.Fprintln(stderr, "No browser could be opened: open the address yourself.")
		} else {
			fmt.Fprintln(stderr, "It should open in your browser. Waiting for you to sign in...")
		}
	}
	var res signInResult
	select {
	case res = <-got:
	case <-ctx.Done():
		return none, errNobody
	}
	if res.err != nil {
		return none, res.err
	}
	return askToken(ctx, server.Token, url.Values{"grant_type": {"authorization_code"}, "client_id": {l.ClientID},
		"code": {res.code}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
}

// account is what GET /v1/me says of the caller.
type account struct {
	User struct {
		Email string `json:"email"`
	} `json:"user"`
	Operator          bool `json:"operator"`
	NeedsSecondFactor bool `json:"operator_second_factor_required"`
}

func whoAmI(ctx context.Context, c *apiClient) (account, error) {
	var a account
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	_, raw, err := c.do(ctx, http.MethodGet, "/v1/me", nil)
	if err != nil {
		return a, err
	}
	if json.Unmarshal(raw, &a) != nil {
		return a, errors.New("the answer to GET /v1/me cannot be read")
	}
	return a, nil
}

func logoutCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura logout", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := urlFlag(fs)
	fs.Usage = func() {
		fmt.Fprint(stderr, logoutUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return parseStatus(err)
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "matura logout:", err)
		return 2
	}
	if fs.NArg() > 0 {
		return fail(fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	path, err := loginPath(*base)
	if err != nil {
		return fail(err)
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stdout, "not signed in to %s\n", strings.TrimRight(*base, "/"))
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), staleLock+2*callTimeout)
	defer cancel()
	unlock, err := lockLogin(ctx, path)
	if err != nil {
		return fail(err)
	}
	defer unlock()
	l, readErr := readLogin(path)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}
	if readErr == nil && l != nil {
		if err := l.revoke(ctx); err != nil {
			fmt.Fprintf(stderr, "matura logout: the sign-in is gone from this computer, and Keycloak could not be told: "+
				"%v. It ends by itself when its session does\n", err)
			return 1
		}
	}
	fmt.Fprintf(stdout, "signed out of %s\n", strings.TrimRight(*base, "/"))
	return 0
}
