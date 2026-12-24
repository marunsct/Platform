// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/secrets"
)

const testKey = "sk-test-0123456789abcdefABCDEF0123456789"

// TestSecretNeverPrints checks that a Config with a key can be printed, marshalled and logged by mistake without
// the key appearing.
func TestSecretNeverPrints(t *testing.T) {
	c := Config{Kind: Anthropic, Model: "claude-opus-5-5", APIKey: NewSecret(testKey)}
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	log.Info("config", "config", c, "key", c.APIKey)
	slog.New(slog.NewTextHandler(&logs, nil)).Info("config", "config", c)
	j, _ := json.Marshal(c)
	out := strings.Join([]string{fmt.Sprintf("%v %+v %#v %s %q", c, c, c, c.APIKey, c.APIKey), string(j), logs.String(),
		(&ConfigError{"api_key", "x"}).Error()}, "\n")
	if strings.Contains(out, testKey) || strings.Contains(out, "0123456789abcdef") {
		t.Fatalf("the key was printed:\n%s", out)
	}
	if !strings.Contains(out, "[redacted]") || c.APIKey.Reveal() != testKey {
		t.Error("Secret lost its value or its mark")
	}
	if NewSecret("").String() != "" {
		t.Error("an empty secret prints as set")
	}
}

func TestClean(t *testing.T) {
	msg := "Incorrect API key provided: " + testKey + ". Also sk-proj-abc...wxyz and Bearer abcdefghijkl. ok\x00"
	got := Clean(msg, NewSecret(testKey))
	if strings.Contains(got, testKey) || strings.Contains(got, "sk-proj") || strings.Contains(got, "abcdefghijkl") ||
		strings.ContainsRune(got, 0) {
		t.Errorf("Clean = %q", got)
	}
	if long := Clean(strings.Repeat("a ", 300), Secret{}); len(long) > 204 {
		t.Errorf("not cut: %d", len(long))
	}
}

func TestValidate(t *testing.T) {
	key := NewSecret(testKey)
	ok := []Config{
		{Kind: Anthropic, APIKey: key},
		{Kind: Anthropic, APIKey: key, Model: "claude-sonnet-5-5", Effort: "low"},
		{Kind: Anthropic, APIKey: key, Effort: NoEffort, BaseURL: "https://gateway.internal.example/anthropic"},
		{Kind: OpenAI, APIKey: key, Model: "gpt-5"},
		{Kind: Local, BaseURL: "http://ollama:11434/v1", Model: "llama3.1"},
		{Kind: Local, BaseURL: "http://127.0.0.1:11434/v1", Model: "llama3.1"},
		{Kind: Local, BaseURL: "http://192.168.1.20:8000/v1", Model: "qwen"},
		{Kind: Local, BaseURL: "https://models.example.com/v1", Model: "m", APIKey: key},
	}
	for _, c := range ok {
		if err := c.Validate(ValidateOptions{}); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	bad := map[string]Config{
		"provider":          {},
		"provider ":         {Kind: "gemini", APIKey: key},
		"provider  ":        {Kind: Fake},
		"base_url":          {Kind: Local, Model: "m"},
		"base_url ":         {Kind: Anthropic, APIKey: key, BaseURL: "http://api.anthropic.com"},
		"base_url  ":        {Kind: Local, Model: "m", BaseURL: "ftp://x/v1"},
		"base_url   ":       {Kind: Local, Model: "m", BaseURL: "http://user:pw@ollama:11434/v1"},
		"base_url    ":      {Kind: Local, Model: "m", BaseURL: "http://ollama:11434/v1?x=1"},
		"base_url     ":     {Kind: Local, Model: "m", BaseURL: "http://169.254.169.254/latest"},
		"base_url      ":    {Kind: Local, Model: "m", BaseURL: "http://metadata.google.internal/v1"},
		"base_url       ":   {Kind: Local, Model: "m", BaseURL: "http://8.8.8.8/v1"},
		"base_url        ":  {Kind: Local, Model: "m", BaseURL: "https://[fe80::1]/v1"},
		"base_url         ": {Kind: Local, Model: "m", BaseURL: "http://[::ffff:169.254.169.254]/v1"},
		"model":             {Kind: Local, BaseURL: "http://ollama:11434/v1"},
		"api_key":           {Kind: OpenAI, Model: "gpt-5"},
		"effort":            {Kind: Anthropic, APIKey: key, Effort: "extreme"},
		"max_output_tokens": {Kind: Anthropic, APIKey: key, MaxOutputTokens: 1 << 20},
	}
	for field, c := range bad {
		err := c.Validate(ValidateOptions{})
		var ce *ConfigError
		if !errors.As(err, &ce) || ce.Field != strings.TrimSpace(field) {
			t.Errorf("%+v: err %v, want a %s error", c, err, strings.TrimSpace(field))
		}
	}
	if err := (Config{Kind: Fake}).Validate(ValidateOptions{Development: true}); err != nil {
		t.Errorf("fake in development: %v", err)
	}
}

func TestAddressRules(t *testing.T) {
	never := []string{"169.254.169.254", "169.254.1.1", "100.100.100.200", "168.63.129.16", "0.0.0.0", "0.1.2.3",
		"224.0.0.1", "255.255.255.255", "240.0.0.1", "::", "fe80::1", "ff02::1", "fd00:ec2::254", "::ffff:169.254.169.254",
		"64:ff9b::a9fe:a9fe", "2002:a9fe:a9fe::1", "2001::1", "192.0.0.192"}
	for _, a := range never {
		if !NeverAllowed(netip.MustParseAddr(a)) {
			t.Errorf("%s is allowed", a)
		}
		for _, scheme := range []string{"http", "https"} {
			if allowedAddr(scheme, netip.MustParseAddr(a)) == nil {
				t.Errorf("%s://%s is allowed", scheme, a)
			}
		}
	}
	local := []string{"127.0.0.1", "::1", "10.1.2.3", "172.17.0.1", "192.168.65.254", "fd12::1", "100.101.1.2", "::ffff:10.0.0.1"}
	for _, a := range local {
		if allowedAddr("http", netip.MustParseAddr(a)) != nil || allowedAddr("https", netip.MustParseAddr(a)) != nil {
			t.Errorf("%s is refused", a)
		}
	}
	for _, a := range []string{"1.1.1.1", "2606:4700::1111", "64:ff9b::808:808"} {
		if allowedAddr("http", netip.MustParseAddr(a)) == nil {
			t.Errorf("plain http to the public %s is allowed", a)
		}
		if allowedAddr("https", netip.MustParseAddr(a)) != nil {
			t.Errorf("https to the public %s is refused", a)
		}
	}
}

type fakeResolver map[string][]string

func (r fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	var out []netip.Addr
	for _, a := range r[host] {
		out = append(out, netip.MustParseAddr(a))
	}
	if len(out) == 0 {
		return nil, errors.New("no such host")
	}
	return out, nil
}

func TestReach(t *testing.T) {
	r := fakeResolver{"ollama": {"172.18.0.5"}, "rebind.example": {"10.0.0.1", "169.254.169.254"},
		"models.example.com": {"93.184.215.14"}, "api.anthropic.com": {"160.79.104.10"}}
	cases := []struct {
		c     Config
		local bool
		err   bool
	}{
		{Config{Kind: Local, BaseURL: "http://ollama:11434/v1"}, true, false},
		{Config{Kind: Local, BaseURL: "http://rebind.example/v1"}, false, true},
		{Config{Kind: Local, BaseURL: "http://models.example.com/v1"}, false, true},
		{Config{Kind: Local, BaseURL: "https://models.example.com/v1"}, false, false},
		{Config{Kind: Anthropic}, false, false},
		{Config{Kind: Local, BaseURL: "http://nowhere.invalid/v1"}, false, true},
	}
	for _, tc := range cases {
		local, err := Reach(context.Background(), tc.c, r)
		if local != tc.local || (err != nil) != tc.err {
			t.Errorf("%s: local %v err %v", tc.c.Endpoint(), local, err)
		}
	}
}

// TestClientGuard checks the dedicated client at connection time: it refuses an address the rules refuse after
// resolution, and never follows a redirect.
func TestClientGuard(t *testing.T) {
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			t.Error("the redirect was followed")
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	hc, err := HTTPClient(Config{Kind: Local, BaseURL: redirect.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := hc.Get(redirect.URL + "/v1/chat/completions")
	if err != nil || resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("redirect: %v %v", resp, err)
	}
	resp.Body.Close()

	// a name that resolved to an allowed address when configured but connects to a refused one
	hc, err = HTTPClient(Config{Kind: Local, BaseURL: "http://localhost:1/v1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := guard{scheme: "http"}
	if err := g.control("tcp", "169.254.169.254:80", nil); !errors.Is(err, ErrRefusedAddress) {
		t.Errorf("guard let a metadata address through: %v", err)
	}
	if err := g.control("tcp", "8.8.8.8:80", nil); !errors.Is(err, ErrRefusedAddress) {
		t.Errorf("guard let plain http to a public address through: %v", err)
	}
	if err := (guard{scheme: "https"}).control("tcp", "8.8.8.8:443", nil); err != nil {
		t.Errorf("guard refused https to a public address: %v", err)
	}
	if _, err := HTTPClient(Config{Kind: Local, BaseURL: "http://169.254.169.254/v1"}, nil); err == nil {
		t.Error("HTTPClient accepted a metadata address")
	}
	_ = hc
}

func TestOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.anthropic.com":       "https://api.anthropic.com:443",
		"https://API.anthropic.com:443/x": "https://api.anthropic.com:443",
		"http://ollama:11434/v1":          "http://ollama:11434",
		"http://[::1]/v1":                 "http://[::1]:80",
	} {
		if got := Origin(in); got != want {
			t.Errorf("Origin(%s) = %s, want %s", in, got, want)
		}
	}
}

// sealer is a stand-in for the installation's key: it "seals" by reversing and tagging with the AAD.
type sealer struct{}

func (sealer) Seal(p []byte, aad string) ([]byte, error) {
	return append([]byte(aad+"|"), rev(p)...), nil
}
func (sealer) Open(c []byte, aad string) ([]byte, error) {
	prefix := []byte(aad + "|")
	if !bytes.HasPrefix(c, prefix) {
		return nil, errors.New("wrong associated data")
	}
	return rev(c[len(prefix):]), nil
}
func (sealer) Fingerprint(p []byte) string { return fmt.Sprintf("fp-%d", len(p)) }

func rev(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		out[len(b)-1-i] = c
	}
	return out
}

func ptr[T any](v T) *T { return &v }

func TestSettingsKeyBinding(t *testing.T) {
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	key := NewSecret(testKey)
	s, ch, err := Apply(Settings{}, Update{Kind: ptr(Anthropic), APIKey: &key, Label: ptr("Model: Claude, at Anthropic"),
		Enabled: ptr(true)}, sealer{}, ValidateOptions{}, now, "op-1")
	if err != nil {
		t.Fatal(err)
	}
	if ch.Key != "set" || s.Version != 1 || s.KeyOrigin != "https://api.anthropic.com:443" || s.KeyFingerprint == "" {
		t.Fatalf("settings %+v changes %+v", s, ch)
	}
	if bytes.Contains(s.KeySealed, []byte(testKey)) {
		t.Error("the key is stored in the clear")
	}
	c, err := s.Config(sealer{})
	if err != nil || c.APIKey.Reveal() != testKey || c.Model != DefaultAnthropicModel {
		t.Fatalf("config %+v: %v", c, err)
	}
	pub, _ := json.Marshal(s.Public())
	if strings.Contains(string(pub), testKey) || strings.Contains(string(pub), "key_sealed") || !strings.Contains(string(pub), `"api_key_set":true`) {
		t.Errorf("public settings: %s", pub)
	}

	// another address without a new key drops the key: it never goes to the new address
	moved, ch, err := Apply(s, Update{BaseURL: ptr("https://gateway.example.com/anthropic")}, sealer{}, ValidateOptions{}, now, "op-1")
	if !IsConfigError(err) {
		t.Fatalf("an enabled configuration without a key was accepted: %+v %+v", moved, ch)
	}
	moved, ch, err = Apply(s, Update{BaseURL: ptr("https://gateway.example.com/anthropic"), Enabled: ptr(false)}, sealer{},
		ValidateOptions{}, now, "op-1")
	if err != nil || ch.Key != "dropped" || len(moved.KeySealed) != 0 {
		t.Fatalf("moved %+v changes %+v: %v", moved, ch, err)
	}
	// the same address in other spelling keeps it
	same, ch, err := Apply(s, Update{BaseURL: ptr("https://API.anthropic.com:443")}, sealer{}, ValidateOptions{}, now, "op-1")
	if err != nil || ch.Key != "" || len(same.KeySealed) == 0 {
		t.Fatalf("same origin: %+v %+v %v", same, ch, err)
	}
	// a stored row whose URL changed behind maturad's back: the key does not open for the new origin
	tampered := s
	tampered.BaseURL = "https://evil.example.com"
	if _, err := tampered.Config(sealer{}); !errors.Is(err, ErrKeyElsewhere) {
		t.Errorf("tampered: %v", err)
	}
	tampered.KeyOrigin = Origin("https://evil.example.com")
	if _, err := tampered.Config(sealer{}); err == nil {
		t.Error("a key sealed for one origin opened for another")
	}
	// removing
	removed, ch, err := Apply(s, Update{RemoveKey: true, Enabled: ptr(false)}, sealer{}, ValidateOptions{}, now, "op-1")
	if err != nil || ch.Key != "removed" || removed.KeyFingerprint != "" {
		t.Errorf("remove: %+v %+v %v", removed, ch, err)
	}
	// nothing changed: same version
	again, ch, _ := Apply(s, Update{Label: ptr("Model: Claude, at Anthropic")}, sealer{}, ValidateOptions{}, now, "op-1")
	if again.Version != s.Version || len(ch.Fields) != 0 {
		t.Errorf("no-op changed the version: %+v", ch)
	}
	// an enabled configuration needs a label
	if _, _, err := Apply(Settings{}, Update{Kind: ptr(Local), BaseURL: ptr("http://ollama:11434/v1"), Model: ptr("llama3.1"),
		Enabled: ptr(true)}, sealer{}, ValidateOptions{}, now, "op-1"); !IsConfigError(err) {
		t.Errorf("enabled without a label: %v", err)
	}
	// a disabled one may be incomplete
	if _, _, err := Apply(Settings{}, Update{Kind: ptr(Local)}, sealer{}, ValidateOptions{}, now, "op-1"); err != nil {
		t.Errorf("a draft was refused: %v", err)
	}
}

// scripted is a provider for the breaker, switch and probe tests.
type scripted struct {
	err       error
	events    []Event
	streamErr error // how the stream ends
	calls     int
}

func (s *scripted) Stream(context.Context, Request) (Stream, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return &sliceStream{events: s.events, err: s.streamErr}, nil
}

type sliceStream struct {
	events []Event
	i      int
	err    error
}

func (s *sliceStream) Next() bool {
	if s.i >= len(s.events) {
		return false
	}
	s.i++
	return true
}
func (s *sliceStream) Event() Event { return s.events[s.i-1] }
func (s *sliceStream) Err() error   { return s.err }
func (s *sliceStream) Close() error { return nil }

func TestBreaker(t *testing.T) {
	p := &scripted{err: &Error{Code: CodeServer, Status: 500}}
	b := NewBreaker(p, 3, time.Minute)
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	b.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if _, err := b.Stream(context.Background(), Request{}); err == nil {
			t.Fatal("no error")
		}
	}
	_, err := b.Stream(context.Background(), Request{})
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeUnavailable || p.calls != 3 {
		t.Fatalf("open breaker: %v after %d calls", err, p.calls)
	}
	now = now.Add(61 * time.Second)
	p.err, p.events = nil, []Event{{Kind: EventDone, Stop: StopEnd}}
	s, err := b.Stream(context.Background(), Request{})
	if err != nil {
		t.Fatal(err)
	}
	for s.Next() {
	}
	if b.failures != 0 {
		t.Error("a success did not reset the breaker")
	}
	// a refused request does not count
	p.err = &Error{Code: CodeBadRequest, Status: 400}
	for i := 0; i < 5; i++ {
		_, _ = b.Stream(context.Background(), Request{})
	}
	if now.Before(b.openUntil) {
		t.Error("bad requests opened the breaker")
	}
}

func TestSwitch(t *testing.T) {
	built := 0
	sw := NewSwitch(func(c Config) (Provider, error) {
		built++
		return &scripted{events: []Event{{Kind: EventDone, Stop: StopEnd, Model: c.Model}}}, nil
	}, ValidateOptions{})
	if _, err := sw.Stream(context.Background(), Request{}); err == nil || built != 0 {
		t.Fatal("an unconfigured switch answered or built a provider")
	}
	if err := sw.Set(Config{Kind: OpenAI, Model: "gpt-5"}); !IsConfigError(err) || built != 0 {
		t.Fatalf("an invalid configuration was built: %v", err)
	}
	if err := sw.Set(Config{Kind: Local, BaseURL: "http://ollama:11434/v1", Model: "a"}); err != nil {
		t.Fatal(err)
	}
	old, _ := sw.Stream(context.Background(), Request{})
	if err := sw.Set(Config{Kind: Local, BaseURL: "http://ollama:11434/v1", Model: "b"}); err != nil {
		t.Fatal(err)
	}
	if !old.Next() || old.Event().Model != "a" {
		t.Error("a stream started before the change did not finish on its provider")
	}
	c, ok := sw.Current()
	if !ok || c.Model != "b" {
		t.Errorf("current = %+v", c)
	}
	sw.Off()
	if _, ok := sw.Current(); ok || sw.Provider() != nil {
		t.Error("off left a provider")
	}
}

func TestProbe(t *testing.T) {
	tool := &ToolCall{ID: "1", Name: ProbeTool, Input: json.RawMessage(`{"ok":true}`)}
	res := Test(context.Background(), &scripted{events: []Event{{Kind: EventToolCall, ToolCall: tool},
		{Kind: EventDone, Stop: StopToolUse, Model: "m"}}}, time.Second)
	if !res.Reachable || !res.OK || !res.ToolCalling || res.Model != "m" {
		t.Errorf("tool-calling model: %+v", res)
	}
	res = Test(context.Background(), &scripted{events: []Event{{Kind: EventText, Text: "secret internal page"},
		{Kind: EventDone, Stop: StopEnd}}}, time.Second)
	if !res.OK || res.ToolCalling || !strings.Contains(res.Advice, "level answers") {
		t.Errorf("text-only model: %+v", res)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), "secret internal page") {
		t.Error("the test result carries the model's text")
	}
	res = Test(context.Background(), &scripted{err: &Error{Code: CodeAuth, Status: 401, Message: "invalid x-api-key"}}, time.Second)
	if !res.Reachable || res.OK || res.Code != CodeAuth || res.Status != 401 {
		t.Errorf("refused key: %+v", res)
	}
	res = Test(context.Background(), &scripted{err: &Error{Code: CodeUnreachable}}, time.Second)
	if res.Reachable || res.Code != CodeUnreachable || res.Advice == "" {
		t.Errorf("unreachable: %+v", res)
	}
}

// the installation's key ring seals the stored key
var _ Sealer = (*secrets.Ring)(nil)
