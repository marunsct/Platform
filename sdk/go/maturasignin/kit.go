// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

// Values of Options.SignOut.
const (
	// SignOutEverywhere ends the person's session in Matura too, and with it their other apps' (the default).
	SignOutEverywhere = "everywhere"
	// SignOutApp ends the session of this app only.
	SignOutApp = "app"
)

// Options are the settings of the kit (contract §13.1). Issuer, ClientID, AppURL and SessionSecrets are required.
type Options struct {
	Issuer         string // MATURA_ISSUER: https://<matura-host>/realms/matura, as in tokens
	InternalIssuer string // MATURA_ISSUER_INTERNAL: where the backend reaches that realm, when it is another address
	ClientID       string // MATURA_CLIENT_ID, else MATURA_AUDIENCE
	ClientSecret   string // MATURA_CLIENT_SECRET; empty for a public client
	AppURL         string // MATURA_APP_URL: the app's own origin, as the browser sees it
	// SessionSecrets (MATURA_SESSION_SECRET: base64, separated by commas) are 32 random bytes or more each. The first
	// seals, all of them open: put a new one first, and drop the old one 12 hours later.
	SessionSecrets [][]byte
	MaturaURL      string // MATURA_URL: where the backend reaches maturad, for the list of organisations
	PortalURL      string // MATURA_PORTAL_URL: the portal for the browser; default MaturaURL + "/portal/"

	Prefix       string // where the routes are mounted; default /auth
	AfterSignIn  string // a path of the app; default /
	AfterSignOut string // a path of the app; default /
	SignOut      string // SignOutEverywhere (default) or SignOutApp

	// Store keeps the sessions on the server. Default: the whole session, sealed, in the browser's cookie.
	Store Store
	// ErrorPage writes the error page in place of the kit's plain one. Where it answers 200, the kit
	// answers p.Status.
	ErrorPage func(w http.ResponseWriter, r *http.Request, p ErrorPage)
	// Revocations and RolePermissions are handed to the verifier (matura.VerifierOptions).
	Revocations     *matura.Revocations
	RolePermissions matura.RolePermissions
	// APIKeys makes routes with WithBearer take API keys too. From the environment when MATURA_URL and MATURA_APP_SECRET
	// (the app's own secret) are set; MATURA_APP is the app's slug when that is not its client id.
	APIKeys *matura.APIKeys

	// HTTPClient makes the calls to the realm and to maturad. Redirects are not followed, and a call to the realm takes
	// 10 seconds at most, whatever it allows.
	HTTPClient *http.Client
	// OnError is told why a request got a 5xx answer or a realm call failed, for the log. Errors hold no token.
	OnError func(r *http.Request, err error)
	// Now is the clock, for tests. It must be safe for concurrent use.
	Now func() time.Time
}

// ErrorPage is what the page of a refusal says.
type ErrorPage struct {
	Code      string // such as not_a_member (contract §13.2)
	Status    int
	Text      string // the default text, in English
	ChooseURL string // "Choose another organisation"
	SignInURL string // "Sign in again"
	PortalURL string // the portal, "" when not known
}

// OptionsFromEnv reads the settings that have an environment variable. Add a Store or others, and give them to New.
func OptionsFromEnv() (Options, error) {
	o := Options{
		Issuer: os.Getenv("MATURA_ISSUER"), InternalIssuer: os.Getenv("MATURA_ISSUER_INTERNAL"),
		ClientID: os.Getenv("MATURA_CLIENT_ID"), ClientSecret: os.Getenv("MATURA_CLIENT_SECRET"),
		AppURL: os.Getenv("MATURA_APP_URL"), MaturaURL: os.Getenv("MATURA_URL"), PortalURL: os.Getenv("MATURA_PORTAL_URL"),
	}
	if o.ClientID == "" {
		o.ClientID = os.Getenv("MATURA_AUDIENCE")
	}
	if own := os.Getenv("MATURA_APP_SECRET"); own != "" && o.MaturaURL != "" && o.ClientID != "" {
		o.APIKeys = matura.NewAPIKeys(matura.NewClient(o.MaturaURL, o.ClientID, own),
			cmp.Or(os.Getenv("MATURA_APP"), o.ClientID))
	}
	secret := os.Getenv("MATURA_SESSION_SECRET")
	if secret == "" {
		return o, errors.New("maturasignin: MATURA_SESSION_SECRET is missing: make one with openssl rand -base64 32")
	}
	var err error
	if o.SessionSecrets, err = parseSecrets(secret); err != nil {
		return o, fmt.Errorf("maturasignin: MATURA_SESSION_SECRET: %w", err)
	}
	return o, nil
}

// FromEnv returns a kit with the settings of the environment.
func FromEnv() (*Kit, error) {
	o, err := OptionsFromEnv()
	if err != nil {
		return nil, err
	}
	return New(o)
}

// Kit signs people in to one app. Make one with New or FromEnv, once: it holds the locks and results that keep a session
// from being refreshed twice. It is safe for concurrent use.
type Kit struct {
	o           Options
	origin      string // of the app, as browsers send it
	names       cookieNames
	keys        []sealKey // of sessions; the first seals
	pendingKeys []sealKey
	client      *http.Client
	matura      *matura.Client // nil without MaturaURL
	locks       locks          // for sessions in cookies; a Store has its own

	mu      sync.Mutex // guards the fields below
	realm   *realm     // nil until discovery succeeded
	finding *discoveryCall
	recent  map[string]result // by the SHA-256 of the refresh token used; for sessions in cookies
}

var prefixRule = regexp.MustCompile(`^(/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)+$`)

// New returns a kit, or an error that names the setting that is missing or unsafe. It makes no call: the realm may start
// after the app.
func New(o Options) (*Kit, error) {
	bad := func(setting, why string) (*Kit, error) {
		return nil, fmt.Errorf("maturasignin: %s: %s", setting, why)
	}
	for _, d := range []struct {
		to    *string
		value string
	}{{&o.Prefix, "/auth"}, {&o.AfterSignIn, "/"}, {&o.AfterSignOut, "/"}, {&o.SignOut, SignOutEverywhere}} {
		if *d.to == "" {
			*d.to = d.value
		}
	}
	for _, s := range []*string{&o.Issuer, &o.InternalIssuer, &o.MaturaURL, &o.Prefix} {
		*s = strings.TrimRight(*s, "/")
	}
	if o.Issuer == "" {
		return bad("Issuer (MATURA_ISSUER)", "it is missing")
	}
	if u, err := webAddress(o.Issuer); err != nil {
		return bad("Issuer (MATURA_ISSUER)", err.Error())
	} else if u.Scheme == "http" && !isLocalhost(u.Hostname()) {
		return bad("Issuer (MATURA_ISSUER)", "it must be https, or http on localhost; "+
			"give the address the backend uses as InternalIssuer (MATURA_ISSUER_INTERNAL)")
	}
	if o.ClientID == "" {
		return bad("ClientID (MATURA_CLIENT_ID)", "it is missing")
	}
	if o.AppURL == "" {
		return bad("AppURL (MATURA_APP_URL)", "it is missing")
	}
	origin, err := parseOrigin(o.AppURL)
	if err != nil {
		return bad("AppURL (MATURA_APP_URL)", err.Error())
	}
	if err := checkSecrets(o.SessionSecrets); err != nil {
		return bad("SessionSecrets (MATURA_SESSION_SECRET)", err.Error())
	}
	if o.PortalURL == "" && o.MaturaURL != "" {
		o.PortalURL = o.MaturaURL + "/portal/"
	}
	for setting, value := range map[string]string{"InternalIssuer (MATURA_ISSUER_INTERNAL)": o.InternalIssuer,
		"MaturaURL (MATURA_URL)": o.MaturaURL, "PortalURL (MATURA_PORTAL_URL)": o.PortalURL} {
		if value == "" {
			continue
		}
		if _, err := webAddress(value); err != nil {
			return bad(setting, err.Error())
		}
	}
	if !prefixRule.MatchString(o.Prefix) {
		return bad("Prefix", "give a path such as /auth")
	}
	if !returnToOK(o.AfterSignIn) || !returnToOK(o.AfterSignOut) {
		return bad("AfterSignIn and AfterSignOut", "give paths of the app, such as /")
	}
	if o.SignOut != SignOutEverywhere && o.SignOut != SignOutApp {
		return bad("SignOut", `give "everywhere" or "app"`)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	k := &Kit{o: o, origin: origin.String(), names: cookieNamesFor(origin),
		recent: map[string]result{}}
	if k.keys, k.pendingKeys, err = deriveKeys(o.SessionSecrets); err != nil {
		return nil, fmt.Errorf("maturasignin: %w", err)
	}
	k.o.SessionSecrets = nil
	k.client = &http.Client{}
	if o.HTTPClient != nil {
		*k.client = *o.HTTPClient
	}
	if k.client.Timeout <= 0 || k.client.Timeout > realmTime {
		k.client.Timeout = realmTime
	}
	// a redirect would carry a code or a refresh token to another address
	k.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if o.MaturaURL != "" {
		k.matura = matura.NewClient(o.MaturaURL, o.ClientID, "")
		k.matura.HTTPClient = k.client
	}
	return k, nil
}

func webAddress(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return nil, errors.New("give an address such as https://id.example.com")
	}
	return u, nil
}

// Prefix is where the routes are, such as /auth: mux.Handle(kit.Prefix()+"/", kit.Handler()).
func (k *Kit) Prefix() string { return k.o.Prefix }

// String names the kit without its secrets.
func (k *Kit) String() string { return "maturasignin for " + k.o.ClientID + " at " + k.origin }

// GoString is String: %#v shows no secret either.
func (k *Kit) GoString() string { return k.String() }

func (k *Kit) now() int64 { return k.o.Now().Unix() }

func (k *Kit) report(r *http.Request, err error) {
	if k.o.OnError != nil && err != nil {
		k.o.OnError(r, err)
	}
}

// Session is who is signed in on a request, in a handler behind Require. As text it names the person and the
// organisation only.
type Session struct {
	Principal *matura.Principal
	// AccessToken is for calls to services that accept this app's tokens. Do not give it to the browser. Empty when
	// the request came with an API key.
	AccessToken string    `json:"-"`
	ExpiresAt   time.Time // of the access token, which the kit refreshes, or of the API key
	kit         *Kit
}

// String names the person and the organisation.
func (s Session) String() string {
	if s.Principal == nil {
		return "nobody"
	}
	return fmt.Sprintf("user %s in organisation %s", s.Principal.UserID, s.Principal.TenantID)
}

// GoString is String: %#v shows no token either.
func (s Session) GoString() string { return s.String() }

// Organisation is one of the person's organisations, for a chooser. Matura decides at every token.
type Organisation struct {
	matura.MyTenant
	Current bool // the session is for this one
}

// ErrNoMaturaURL: the list of organisations needs Options.MaturaURL.
var ErrNoMaturaURL = errors.New("maturasignin: set MaturaURL (MATURA_URL) to list organisations")

// ErrKeyNotAllowed: the request came with an API key, which works in one organisation.
var ErrKeyNotAllowed = errors.New("maturasignin: an API key lists no organisations")

// Organisations lists the person's organisations, from maturad.
func (s *Session) Organisations(ctx context.Context) ([]Organisation, error) {
	if s.Principal != nil && s.Principal.APIKey != nil {
		return nil, ErrKeyNotAllowed
	}
	if s.kit == nil || s.kit.matura == nil {
		return nil, ErrNoMaturaURL
	}
	mine, err := s.kit.matura.MyTenants(ctx, s.AccessToken)
	if err != nil {
		return nil, err
	}
	out := make([]Organisation, len(mine))
	for i, t := range mine {
		out[i] = Organisation{t, t.ID == s.Principal.TenantID}
	}
	return out, nil
}

type sessionKey struct{}

// SessionFrom returns the session of a request that came through Require, or nil.
func SessionFrom(ctx context.Context) *Session {
	s, _ := ctx.Value(sessionKey{}).(*Session)
	return s
}
