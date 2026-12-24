// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/version"
)

type examination struct {
	OK     bool        `json:"ok"`
	Checks []diagnosis `json:"checks"`
}

func (e examination) of(check string) diagnosis {
	for _, c := range e.Checks {
		if c.Check == check {
			return c
		}
	}
	return diagnosis{}
}

func runDoctor(t *testing.T, args ...string) (int, examination, string) {
	t.Helper()
	code, out, errs := runMatura(append([]string{"doctor", "--json"}, args...)...)
	var e examination
	if err := json.Unmarshal([]byte(out), &e); err != nil {
		t.Fatalf("exit %d: %v\n%s%s", code, err, out, errs)
	}
	if e.OK != (code == 0) || len(e.Checks) != 7 {
		t.Errorf("exit %d, %+v", code, e)
	}
	for _, c := range e.Checks {
		if c.Status == broken && c.Fix == "" {
			t.Errorf("no fix for %+v", c)
		}
	}
	return code, e, out
}

// TestDoctor: everything in order, and then each thing that can be wrong.
func TestDoctor(t *testing.T) {
	i := newInstallation(t)
	i.stats["version"] = version.Get().Version
	i.signIn()
	expect := func(what string, wantCode int, check, status, detail string) {
		t.Helper()
		code, e, out := runDoctor(t)
		if got := e.of(check); code != wantCode || got.Status != status || !strings.Contains(got.Detail, detail) {
			t.Errorf("%s: exit %d, %+v\n%s", what, code, got, out)
		}
		i.quiet(out)
	}
	expect("all well", 0, "version", healthy, "both")
	code, out, _ := runMatura("doctor")
	if code != 0 || !strings.Contains(out, "ok       sign-in        ana@example.test, by matura login") {
		t.Errorf("as text: exit %d\n%s", code, out)
	}

	i.stats["version"] = "0.0.1"
	expect("another version", 0, "version", doubtful, "0.0.1")
	delete(i.stats, "version")
	expect("a maturad that does not say", 0, "version", doubtful, "older")

	i.acr = "1"
	i.signIn()
	expect("no second factor, and none asked", 0, "second factor", doubtful, "")
	i.me["operator"], i.me["operator_second_factor_required"] = false, true
	expect("no second factor", 1, "second factor", broken, "")
	delete(i.me, "operator_second_factor_required")
	expect("not an operator", 1, "operator", broken, "not an operator")
	i.me["operator"] = true

	t.Setenv("MATURA_TOKEN", "SECRET-stale")
	i.made = append(i.made, "SECRET-stale")
	expect("a token maturad does not take", 1, "sign-in", broken, "MATURA_TOKEN: maturad answered 401")
	t.Setenv("MATURA_TOKEN", "")
	t.Setenv("MATURA_DEV_USER", uuid.NewString())
	expect("a development setting", 1, "sign-in", broken, "MATURA_DEV_USER")
	t.Setenv("MATURA_DEV_USER", "")
	if code, _, _ := runMatura("logout"); code != 0 {
		t.Fatal("logout")
	}
	expect("not signed in", 1, "sign-in", broken, "not signed in")

	i.config = nil // null: no JSON object of maturad's
	expect("no configuration", 1, "sign-in", broken, "")
}

// TestDoctorAddressAndClock: nothing answers, something that is not ready does, and a clock is off.
func TestDoctorAddressAndClock(t *testing.T) {
	newInstallation(t)
	code, e, _ := runDoctor(t, "--url", "http://127.0.0.1:1")
	if code != 1 || e.of("address").Status != broken || e.of("sign-in").Status != skipped {
		t.Errorf("no answer: %d %+v", code, e)
	}
	ready, off := http.StatusServiceUnavailable, time.Duration(0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().Add(off).UTC().Format(http.TimeFormat))
		w.WriteHeader(ready)
	}))
	defer srv.Close()
	code, e, _ = runDoctor(t, "--url", srv.URL)
	if code != 1 || e.of("address").Status != broken || e.of("clock").Status != healthy || e.of("mode").Status != broken {
		t.Errorf("not ready: %d %+v", code, e)
	}
	ready = http.StatusOK
	for _, off = range []time.Duration{-150 * time.Second, 150 * time.Second} {
		if _, e, _ = runDoctor(t, "--url", srv.URL); e.of("clock").Status != broken || !strings.Contains(e.of("clock").Detail, "2m") {
			t.Errorf("a clock off by %s: %+v", off, e.of("clock"))
		}
	}
}

// TestDoctorAgainstMaturad: a development installation, and an operator token, against maturad itself.
func TestDoctorAgainstMaturad(t *testing.T) {
	srv := realMaturad(t)
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "")
	t.Setenv("MATURA_DEV_USER", uuid.NewString())
	code, e, out := runDoctor(t)
	// the test's maturad has no portal configuration, so it does not say it is in development mode
	if e.of("address").Status != healthy || e.of("clock").Status != healthy {
		t.Errorf("exit %d\n%s", code, out)
	}
}
