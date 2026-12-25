// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

// TestVectors holds the kit to docs/contract/signin-vectors.json, which every implementation of contract §13 reads.
func TestVectors(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/contract/signin-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	type derived struct {
		Info   string
		KeyHex string `json:"key_hex"`
		KeyID  string `json:"key_id"`
	}
	type rule struct {
		Value    string
		Accepted bool
	}
	var v struct {
		Now  int64
		Keys []struct {
			Name, Secret    string
			Session, Signin derived
		}
		SecretsSetting []struct {
			Name, Value string
			Secrets     *int
		} `json:"secrets_setting"`
		Sealing []struct {
			Name, Secret, Use, Plaintext, Value string
			Associated                          string `json:"associated_data"`
			Nonce                               string `json:"nonce_hex"`
		}
		Opening []struct {
			Name, Value, Plaintext string
			Secrets                []string
			Associated             string `json:"associated_data"`
			Opens, Reseal          bool
		}
		Splitting struct {
			Name, Alphabet string
			Split          []struct {
				Length int
				Set    map[string]int
				Clear  []string
				Error  string
			}
			Join []struct {
				Name    string
				Cookies map[string]string
				Value   *string
			}
			Cap []struct {
				Lengths map[string]int
				Read    bool
			}
		}
		ReturnTo []rule `json:"return_to"`
		AppURL   []struct {
			Value   string
			Origin  *string
			Secure  bool
			Cookies struct{ Session, Signin, Retry string }
		} `json:"app_url"`
		Endpoints []struct {
			Name, Issuer string
			Internal     string `json:"internal_issuer"`
			Cases        []struct{ Found, Use, Address string }
		}
		Authorization []struct {
			Name, Prefix, State, Verifier, Organisation string
			ClientID                                    string `json:"client_id"`
			AppURL                                      string `json:"app_url"`
			StepUp                                      bool   `json:"step_up"`
			Parameters                                  map[string]string
		}
		Organisation []rule
		Pending      struct {
			Add []struct {
				Name          string
				Now           int64
				Before, After string
				New           pendingSignIn
			}
			Take []struct {
				Name                 string
				Now                  int64
				Before, State, After string
				Found                *pendingSignIn
			}
		} `json:"pending_signins"`
		CrossSite []struct {
			AppURL   string `json:"app_url"`
			Headers  map[string]string
			Accepted bool
		} `json:"cross_site"`
		Navigation []struct {
			Method           string
			Headers          map[string]string
			Navigation, Page bool
		}
		Errors []struct {
			Code, Text string
			Status     int
		}
		ErrorPage struct {
			Headers map[string]string
			Cases   []struct {
				Code, Prefix, HTML string
				PortalURL          string `json:"portal_url"`
			}
		} `json:"error_page"`
		CallbackErrors []struct {
			Error, First, Second string
			Description          string `json:"error_description"`
		} `json:"callback_errors"`
		TokenErrors []struct {
			Status  int
			Body    string
			First   string `json:"code_first"`
			Second  string `json:"code_second"`
			Refresh string
		} `json:"token_errors"`
		Store        struct{ ID, Half, Cookie, H string }
		LogoutTokens struct {
			Issuer   string
			ClientID string `json:"client_id"`
			Now      int64
			JWKS     matura.JWKS
			Cases    []struct {
				Name, Token, SID string
				Valid            bool
			}
		} `json:"logout_tokens"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	header := func(m map[string]string) http.Header {
		h := http.Header{}
		for k, x := range m {
			h.Set(k, x)
		}
		return h
	}

	for _, k := range v.Keys {
		s, p, err := testKeys(k.Secret)
		if err != nil {
			t.Fatalf("keys %s: %v", k.Name, err)
		}
		for got, want := range map[*sealKey]derived{&s[0]: k.Session, &p[0]: k.Signin} {
			if hex.EncodeToString(got.key) != want.KeyHex || got.id != want.KeyID {
				t.Errorf("keys %s, %s: %x %s", k.Name, want.Info, got.key, got.id)
			}
		}
	}
	for _, c := range v.SecretsSetting {
		s, _, err := testKeys(c.Value)
		if (err == nil) != (c.Secrets != nil) || c.Secrets != nil && len(s) != *c.Secrets {
			t.Errorf("secrets_setting %s: %d secrets, %v", c.Name, len(s), err)
		}
	}
	for _, c := range v.Sealing {
		s, p, _ := testKeys(c.Secret)
		if c.Use == "signin" {
			s = p
		}
		nonce, _ := hex.DecodeString(c.Nonce)
		if got, err := s[0].sealWith(nonce, c.Associated, c.Plaintext); err != nil || got != c.Value {
			t.Errorf("sealing %s: %s, %v", c.Name, got, err)
		}
	}
	for _, c := range v.Opening {
		keys, _, _ := testKeys(strings.Join(c.Secrets, ","))
		text, used, err := openSealed(keys, c.Associated, c.Value)
		if (err == nil) != c.Opens || text != c.Plaintext || c.Opens && (used.id != keys[0].id) != c.Reseal {
			t.Errorf("opening %s: %q, %v", c.Name, text, err)
		}
	}
	names := cookieNames{session: v.Splitting.Name}
	for _, c := range v.Splitting.Split {
		value := strings.Repeat(v.Splitting.Alphabet, c.Length/64+1)[:c.Length]
		parts := splitSession(v.Splitting.Name, value)
		if (parts == nil) != (c.Error != "") {
			t.Errorf("split %d: %v", c.Length, parts)
			continue
		}
		sizes := map[string]int{}
		for n, p := range parts {
			sizes[n] = len(p)
			if slices.Contains(c.Clear, n) || !names.isSession(n) {
				t.Errorf("split %d sets %s", c.Length, n)
			}
		}
		if !maps.Equal(sizes, c.Set) && c.Error == "" || c.Error == "" && joinSession(v.Splitting.Name, parts) != value {
			t.Errorf("split %d: %v, want %v", c.Length, sizes, c.Set)
		}
	}
	for _, c := range v.Splitting.Join {
		want := ""
		if c.Value != nil {
			want = *c.Value
		}
		if got := joinSession(v.Splitting.Name, c.Cookies); got != want {
			t.Errorf("join %s: %q, want %q", c.Name, got, want)
		}
	}
	for _, c := range v.Splitting.Cap {
		cookies := map[string]string{"other": strings.Repeat("x", 9000)}
		for n, l := range c.Lengths {
			cookies[n] = strings.Repeat("x", l)
		}
		if readable(names, cookies) != c.Read {
			t.Errorf("cap %v: want read %v", c.Lengths, c.Read)
		}
	}
	for _, c := range v.ReturnTo {
		if returnToOK(c.Value) != c.Accepted {
			t.Errorf("return_to %q: want %v", c.Value, c.Accepted)
		}
		if c.Accepted { // a browser stays at the app
			if u, err := url.Parse("https://notes.example.com/auth/callback"); err != nil {
				t.Fatal(err)
			} else if to, err := u.Parse(c.Value); err != nil || to.Host != u.Host || to.Scheme != "https" {
				t.Errorf("return_to %q leads to %v, %v", c.Value, to, err)
			}
		}
	}
	for _, c := range v.AppURL {
		u, err := parseOrigin(c.Value)
		if (err == nil) != (c.Origin != nil) {
			t.Errorf("app_url %q: %v, %v", c.Value, u, err)
			continue
		}
		if err == nil {
			want := cookieNames{c.Cookies.Session, c.Cookies.Signin, c.Cookies.Retry, c.Secure}
			if u.String() != *c.Origin || cookieNamesFor(u) != want {
				t.Errorf("app_url %q: %s %+v", c.Value, u, cookieNamesFor(u))
			}
		}
	}
	for _, e := range v.Endpoints {
		for _, c := range e.Cases {
			use := backendAddress
			if c.Use == "browser" {
				use = browserAddress
			}
			if got := use(c.Found, e.Issuer, e.Internal); got != c.Address {
				t.Errorf("endpoints %s: %s for the %s is %s, want %s", e.Name, c.Found, c.Use, got, c.Address)
			}
		}
	}
	for _, c := range v.Authorization {
		got := map[string]string{}
		for k, x := range authorizationParameters(c.ClientID, c.AppURL, c.Prefix, pendingSignIn{State: c.State,
			Verifier: c.Verifier, Org: c.Organisation, StepUp: c.StepUp}) {
			got[k] = x[0]
		}
		if !maps.Equal(got, c.Parameters) {
			t.Errorf("authorization %s: %v", c.Name, got)
		}
	}
	for _, c := range v.Organisation {
		if organisationRule.MatchString(c.Value) != c.Accepted {
			t.Errorf("organisation %q: want %v", c.Value, c.Accepted)
		}
	}
	list := func(s string) (l pendingList) { _ = json.Unmarshal([]byte(s), &l); return l }
	for _, c := range v.Pending.Add {
		if got := compactJSON(list(c.Before).add(c.New, c.Now)); got != c.After {
			t.Errorf("pending add %s: %s", c.Name, got)
		}
	}
	for _, c := range v.Pending.Take {
		found, rest := list(c.Before).take(c.State, c.Now)
		got := ""
		if len(rest.P) > 0 {
			got = compactJSON(rest)
		}
		if (found == nil) != (c.Found == nil) || found != nil && *found != *c.Found || got != c.After {
			t.Errorf("pending take %s: %+v, %s", c.Name, found, got)
		}
	}
	for _, c := range v.CrossSite {
		if u, err := parseOrigin(c.AppURL); err != nil {
			t.Fatal(err)
		} else if sameSite(u.String(), header(c.Headers)) != c.Accepted {
			t.Errorf("cross_site %v: want %v", c.Headers, c.Accepted)
		}
	}
	for _, c := range v.Navigation {
		if page, nav := wantsPage(c.Method, header(c.Headers)); page != c.Page || nav != c.Navigation {
			t.Errorf("navigation %s %v: page %v, navigation %v", c.Method, c.Headers, page, nav)
		}
	}
	if len(v.Errors) != len(errorTexts) {
		t.Errorf("%d errors, want %d", len(v.Errors), len(errorTexts))
	}
	for _, c := range v.Errors {
		if e := errorTexts[c.Code]; e.status != c.Status || e.text != c.Text {
			t.Errorf("error %s: %+v", c.Code, e)
		}
	}
	if !maps.Equal(v.ErrorPage.Headers, errorHeaders) {
		t.Errorf("error_page: headers %v", errorHeaders)
	}
	if len(v.ErrorPage.Cases) < len(errorTexts) {
		t.Errorf("%d error pages", len(v.ErrorPage.Cases))
	}
	for _, c := range v.ErrorPage.Cases {
		if got := errorHTML(c.Code, c.Prefix, c.PortalURL); got != c.HTML {
			t.Errorf("error_page %s:\n%s", c.Code, got)
		}
	}
	for _, c := range v.CallbackErrors {
		first, second := callbackError(c.Error, c.Description, false), callbackError(c.Error, c.Description, true)
		if first != c.First || second != c.Second {
			t.Errorf("callback_errors %s %s: %s, then %s", c.Error, c.Description, first, second)
		}
	}
	for _, c := range v.TokenErrors {
		first, refresh := tokenError(c.Status, []byte(c.Body), false)
		second, _ := tokenError(c.Status, []byte(c.Body), true)
		if first != c.First || second != c.Second || refresh != c.Refresh {
			t.Errorf("token_errors %d %s: %s, %s, %s", c.Status, c.Body, first, second, refresh)
		}
	}
	if v.Store.Cookie != "v1.s."+v.Store.ID+"."+v.Store.Half || hashed(v.Store.Half) != v.Store.H {
		t.Errorf("store: %+v", v.Store)
	}

	l := v.LogoutTokens
	verifier, err := matura.NewVerifier(matura.VerifierOptions{Issuer: l.Issuer, Audience: l.ClientID, JWKS: &l.JWKS,
		Now: func() time.Time { return time.Unix(l.Now, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range l.Cases {
		sid, err := verifier.VerifyLogoutToken(t.Context(), c.Token)
		if (err == nil) != c.Valid || sid != c.SID {
			t.Errorf("logout_tokens %s: %q, %v", c.Name, sid, err)
		}
	}
}

func testKeys(setting string) (sessions, pending []sealKey, err error) {
	secrets, err := parseSecrets(setting)
	if err != nil {
		return nil, nil, err
	}
	return deriveKeys(secrets)
}
