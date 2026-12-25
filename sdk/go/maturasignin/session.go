// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

const (
	sessionTime  = 12 * 60 * 60 // seconds from the sign-in
	refreshEarly = 30           // seconds before the access token's end
	recentTime   = 15 * time.Second
	recentMax    = 1000
)

// record is a session's contents (contract §13.3).
type record struct {
	V              int    `json:"v"`
	ID             string `json:"id"`
	Start          int64  `json:"iat"`
	End            int64  `json:"end"`
	Expires        int64  `json:"exp"`
	Access         string `json:"at"`
	Refresh        string `json:"rt"`
	RefreshExpires int64  `json:"rexp"`
	SID            string `json:"sid"`
	Half           string `json:"h,omitempty"` // with a store: the SHA-256 of the cookie's last part
}

func (s *record) over(now int64) bool {
	return now >= s.End || (now >= s.Expires && s.RefreshExpires != 0 && now >= s.RefreshExpires)
}

// whose reads the person and the organisation of the session's access token. It is not verified here: the kit verified it
// before it sealed it, and it may be over by now.
func (s *record) whose() (sub, tid string) {
	var c struct {
		Sub string `json:"sub"`
		Tid string `json:"tid"`
	}
	if parts := strings.Split(s.Access, "."); len(parts) == 3 {
		if raw, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
			_ = json.Unmarshal(raw, &c)
		}
	}
	return c.Sub, c.Tid
}

var storedCookie = regexp.MustCompile(`^v1\.s\.([A-Za-z0-9_-]{22})\.([A-Za-z0-9_-]{43})$`)

func associatedInStore(id string) string { return "matura-store:" + id }

// load reads the request's session. Nil without an error: there is none, or it does not open, or it is over; which one
// is nobody's business. An error is the store's.
func (k *Kit) load(ctx context.Context, r *http.Request) (*record, error) {
	cookies := cookieMap(r)
	if !readable(k.names, cookies) {
		return nil, nil
	}
	value := joinSession(k.names.session, cookies)
	if value == "" {
		return nil, nil
	}
	associated, half := k.names.session, ""
	if k.o.Store != nil {
		m := storedCookie.FindStringSubmatch(value)
		if m == nil {
			return nil, nil
		}
		contents, err := k.o.Store.Get(ctx, m[1])
		if err != nil {
			return nil, fmt.Errorf("maturasignin: the session store: %w", err)
		}
		value, associated, half = string(contents), associatedInStore(m[1]), m[2]
	}
	text, _, err := openSealed(k.keys, associated, value)
	if err != nil {
		return nil, nil
	}
	var s record
	if json.Unmarshal([]byte(text), &s) != nil || s.V != 1 || s.over(k.now()) {
		return nil, nil
	}
	if k.o.Store != nil && subtle.ConstantTimeCompare([]byte(s.Half), []byte(hashed(half))) != 1 {
		return nil, nil
	}
	return &s, nil
}

// put writes a session to the store.
func (k *Kit) put(ctx context.Context, s *record) error {
	v, err := k.keys[0].seal(associatedInStore(s.ID), compactJSON(s))
	if err == nil {
		err = k.o.Store.Set(ctx, s.ID, s.SID, []byte(v), time.Duration(s.End-k.now())*time.Second)
	}
	if err != nil {
		return fmt.Errorf("maturasignin: the session store: %w", err)
	}
	return nil
}

// drop deletes a session from the store, if there is one.
func (k *Kit) drop(ctx context.Context, r *http.Request, s *record) {
	if k.o.Store == nil || s == nil {
		return
	}
	if err := k.o.Store.Delete(ctx, s.ID); err != nil {
		k.report(r, fmt.Errorf("maturasignin: the session store: %w", err))
	}
}

// --- one refresh at a time ---

// result is what became of a refresh token that was used: the session that followed, or signedOut or spent.
type result struct {
	next    *record
	outcome string
	at      time.Time
}

func (k *Kit) keep(token string, next *record, outcome string) {
	if k.o.Store != nil {
		return // the store has the session itself
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.o.Now()
	key := hashed(token)
	if _, there := k.recent[key]; !there && len(k.recent) >= recentMax {
		oldest := ""
		for h, x := range k.recent {
			if now.Sub(x.at) >= recentTime {
				delete(k.recent, h)
			} else if oldest == "" || x.at.Before(k.recent[oldest].at) {
				oldest = h
			}
		}
		if len(k.recent) >= recentMax {
			delete(k.recent, oldest)
		}
	}
	k.recent[key] = result{next, outcome, now}
}

func (k *Kit) kept(token string) (result, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	x, ok := k.recent[hashed(token)]
	return x, ok && k.o.Now().Sub(x.at) < recentTime
}

func (k *Kit) lock(ctx context.Context, id string) (func(), error) {
	if k.o.Store != nil {
		return k.o.Store.Lock(ctx, id)
	}
	return k.locks.lock(ctx, id)
}

// newest is the last session known for the request's session s: read again from the store, or found by following the
// results kept. outcome is "", or signedOut or spent; with spent the last session is given too. The lock is held.
func (k *Kit) newest(ctx context.Context, r *http.Request, s *record) (last *record, outcome string, err error) {
	if k.o.Store != nil {
		if last, err = k.load(ctx, r); err == nil && last == nil {
			outcome = signedOut
		}
		return last, outcome, err
	}
	for range recentMax {
		x, ok := k.kept(s.Refresh)
		switch {
		case !ok:
			return s, "", nil
		case x.outcome == signedOut:
			return nil, signedOut, nil
		case x.outcome != "":
			return s, x.outcome, nil
		}
		s = x.next
	}
	return nil, signedOut, nil
}

// refresh is step 4 of require: the session after s, refreshed unless another request has just done so. An outcome other
// than "" is one of the contract's refresh outcomes.
func (k *Kit) refresh(ctx context.Context, r *http.Request, rl *realm, s *record) (*record, string) {
	unlock, err := k.lock(ctx, s.ID)
	if err != nil {
		k.report(r, fmt.Errorf("maturasignin: the lock of a session: %w", err))
		return nil, unavailable
	}
	defer unlock()
	last, outcome, err := k.newest(ctx, r, s)
	if err != nil {
		k.report(r, err)
		return nil, unavailable
	}
	if outcome != "" {
		return nil, outcome
	}
	_, org := s.whose()
	if last.Refresh != s.Refresh {
		_, now := last.whose()
		if now != org && k.o.Store == nil {
			return nil, spent // nothing runs in an organisation its sender did not see
		}
		org = now
		if _, err := rl.verifier.VerifyClaims(ctx, last.Access); err == nil && k.now() < last.Expires {
			return last, ""
		}
	}
	next, _, outcome := k.exchange(ctx, r, rl, last, org)
	return next, outcome
}

// exchange uses the refresh token of s for a session in org, and keeps what came of it. The lock is held.
func (k *Kit) exchange(ctx context.Context, r *http.Request, rl *realm, s *record, org string) (*record, *matura.Principal, string) {
	ctx = context.WithoutCancel(ctx) // from here on a refresh token is used up: its answer is kept even if nobody waits
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {s.Refresh}}
	if org != "" {
		form.Set("matura_tenant", org)
	}
	status, body := k.post(r, rl.token, form)
	if status != http.StatusOK {
		_, outcome := tokenError(status, body, false)
		switch outcome {
		case spent:
			k.keep(s.Refresh, nil, spent)
			k.drop(ctx, r, s)
		case sessionExpired:
			k.keep(s.Refresh, nil, signedOut)
			k.drop(ctx, r, s)
		}
		return nil, nil, outcome
	}
	next, p, err := k.readTokens(ctx, rl, body, *s)
	if err == nil {
		sub, _ := s.whose()
		if p.UserID != sub || p.TenantID == "" || (org != "" && p.TenantID != org && p.TenantSlug != org) {
			err = errors.New("maturasignin: a refresh gave a token for another person or organisation")
		}
	}
	if err != nil {
		k.report(r, err)
		k.keep(s.Refresh, nil, signedOut)
		k.drop(ctx, r, s)
		return nil, nil, signedOut
	}
	if k.o.Store != nil {
		// a back-channel logout does not wait for the lock: what it deleted meanwhile stays deleted
		if there, err := k.o.Store.Get(ctx, s.ID); err == nil && there == nil {
			return nil, nil, signedOut
		}
		if err := k.put(ctx, next); err != nil {
			k.report(r, err)
			return nil, nil, unavailable
		}
	}
	k.keep(s.Refresh, next, "")
	return next, p, ""
}

// --- cookies ---

func cookieMap(r *http.Request) map[string]string {
	out := map[string]string{}
	for _, c := range r.Cookies() {
		if _, seen := out[c.Name]; !seen {
			out[c.Name] = c.Value
		}
	}
	return out
}

// setCookie sets a cookie, or clears it with a negative age.
func (v *visit) setCookie(name, value string, age int) {
	http.SetCookie(v.w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: age, Secure: v.k.names.secure,
		HttpOnly: true, SameSite: http.SameSiteLaxMode})
	v.noStore()
	v.cookies = true
}

// clearSession clears the session cookies the request had, but for those in keep.
func (v *visit) clearSession(keep map[string]string) {
	for name := range cookieMap(v.r) {
		if _, kept := keep[name]; v.k.names.isSession(name) && !kept {
			v.setCookie(name, "", -1)
		}
	}
}

// setSession gives the browser the session s; false when it is too large for cookies, and then nothing is set. With a
// store the cookie changes only at a sign-in, with half.
func (v *visit) setSession(s *record, half string) bool {
	k := v.k
	var parts map[string]string
	switch {
	case k.o.Store == nil:
		value, err := k.keys[0].seal(k.names.session, compactJSON(s))
		if err != nil {
			return false
		}
		parts = splitSession(k.names.session, value)
	case half == "":
		return true
	default:
		parts = map[string]string{k.names.session: "v1.s." + s.ID + "." + half}
	}
	if parts == nil {
		return false
	}
	v.clearSession(parts)
	for name, part := range parts {
		v.setCookie(name, part, int(s.End-k.now()))
	}
	return true
}

func (k *Kit) pending(r *http.Request) pendingList {
	var l pendingList
	if text, _, err := openSealed(k.pendingKeys, k.names.pending, cookieMap(r)[k.names.pending]); err == nil {
		_ = json.Unmarshal([]byte(text), &l)
	}
	return l
}

func (v *visit) setPending(l pendingList) {
	if len(l.P) > 0 {
		if value, err := v.k.pendingKeys[0].seal(v.k.names.pending, compactJSON(l)); err == nil {
			v.setCookie(v.k.names.pending, value, pendingAge)
			return
		}
	}
	v.setCookie(v.k.names.pending, "", -1)
}
