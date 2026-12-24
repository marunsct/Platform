// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The client every command that asks maturad as an operator uses. (matura data agent asks as the app: dataagent.go.)

// credentials sign requests to maturad: with a token (MATURA_TOKEN), else on a development installation as a user
// (MATURA_DEV_USER), else with the sign-in `matura login` kept for this maturad.
type credentials struct {
	token   string
	devUser string
	login   *login
}

// credentialsFor reads the environment, which wins, and then the sign-in kept for the maturad at base.
func credentialsFor(base string) (credentials, error) {
	if t := os.Getenv("MATURA_TOKEN"); t != "" {
		return credentials{token: t}, nil
	}
	if u := os.Getenv("MATURA_DEV_USER"); u != "" {
		return credentials{devUser: u}, nil
	}
	l, err := keptLogin(base)
	return credentials{login: l}, err
}

func (c credentials) none() bool { return c.token == "" && c.devUser == "" && c.login == nil }

// authorize signs req and returns the token it sent, "" when it sent none.
func (c credentials) authorize(req *http.Request) (string, error) {
	token := c.token
	switch {
	case token != "":
	case c.devUser != "":
		// development installs (MATURA_AUTH=dev) only
		req.Header.Set("X-Matura-Dev-User", c.devUser)
		req.Header.Set("X-Matura-Dev-Operator", "true")
	case c.login != nil:
		var err error
		if token, err = c.login.token(req.Context()); err != nil {
			return "", err
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return token, nil
}

// apiClient sends requests to one maturad.
type apiClient struct {
	base  string
	creds credentials
}

func newAPIClient(base string) (*apiClient, error) {
	creds, err := credentialsFor(base)
	return &apiClient{base: strings.TrimRight(base, "/"), creds: creds}, err
}

// noRedirects reports a redirect instead of following it: it would turn a PUT into something else, or carry a token
// elsewhere.
var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// maxAnswer is the most of an answer that is read: an import's results are the longest.
const maxAnswer = 64 << 20

// signInHint says how to sign in, for a request that carried nothing.
const signInHint = "set MATURA_TOKEN (or run `matura login`), or on a development stack MATURA_DEV_USER to any UUID"

// do sends a request, with body as JSON when it is not nil and header as pairs of name and value, and returns the
// status and body of a success. Any other status is an *apiError.
func (c *apiClient) do(ctx context.Context, method, path string, body []byte, header ...string) (int, json.RawMessage, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	token, err := c.creds.authorize(req)
	if err != nil {
		return 0, nil, err
	}
	res, err := noRedirects.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return res.StatusCode, nil, err
	}
	if res.StatusCode/100 == 2 {
		return res.StatusCode, raw, nil
	}
	e := &apiError{Status: res.StatusCode}
	var p struct{ Type, Detail string }
	_ = json.Unmarshal(raw, &p)
	e.Type, e.Detail = strings.TrimPrefix(p.Type, problemPrefix), p.Detail
	if token != "" { // whatever answered may repeat what it was sent
		e.Detail = strings.ReplaceAll(e.Detail, token, "[token]")
	}
	switch to, err := res.Location(); {
	case res.StatusCode == http.StatusUnauthorized && c.creds.none():
		e.Hint = signInHint
	case res.StatusCode == http.StatusUnauthorized && c.creds.login != nil:
		e.Hint = "run `matura login` again"
	case res.StatusCode/100 == 3 && err == nil:
		e.Hint = "it sends requests on to " + to.Scheme + "://" + to.Host + ": is MATURA_URL right?"
	}
	return res.StatusCode, raw, e
}

const problemPrefix = "urn:matura:problem:"

// apiError is a status of maturad's that is not a success.
type apiError struct {
	Status int
	Type   string // the problem's type without its prefix, such as operator-token-scope
	Detail string
	Hint   string // what to do about it, when that is known
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("maturad answered %d %s: %s", e.Status, http.StatusText(e.Status), e.Detail)
	if e.Hint != "" {
		msg += " (" + e.Hint + ")"
	}
	return msg
}

// refusal is maturad saying no to what was asked, as opposed to not being able to ask.
type refusal struct{ msg string }

func (r refusal) Error() string { return r.msg }

// refused turns the statuses that say no to what was sent (400, 409, 422) into a refusal and leaves other errors.
func refused(err error) error {
	var e *apiError
	if errors.As(err, &e) {
		switch e.Status {
		case http.StatusBadRequest, http.StatusConflict, http.StatusUnprocessableEntity:
			return refusal{err.Error()}
		}
	}
	return err
}

// parseStatus is the exit status for what flag.Parse returned: asking for help is no mistake.
func parseStatus(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

// wantsHelp says whether the first argument asks for help.
func wantsHelp(args []string) bool {
	return len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help" || args[0] == "help")
}

func urlFlag(fs *flag.FlagSet) *string {
	return fs.String("url", envOr("MATURA_URL", "http://localhost:6001"), "maturad's address")
}

// writePrivate writes a file only its owner can read, in one step: an interrupted run leaves the old file or the new.
func writePrivate(path string, content []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*") // made with mode 0600
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() // nothing to remove once renamed
	_, err = f.Write(content)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// checkSafeAddress refuses to send secrets in the clear: https, or http to this computer.
func checkSafeAddress(what, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s has no usable address", what)
	}
	if u.Scheme == "https" || u.Scheme == "http" && loopback(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("%s is at %s://%s: signing in needs https, except on this computer", what, u.Scheme, u.Host)
}

// loopback says whether a host is this computer.
func loopback(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

// callTimeout is how long one request of login, logout, token and doctor may take.
const callTimeout = 30 * time.Second
