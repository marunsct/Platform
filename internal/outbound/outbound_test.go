// SPDX-License-Identifier: Apache-2.0

package outbound_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/outbound"
)

func TestPublic(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "127.9.9.9", "::1", "10.1.2.3", "172.16.0.1", "172.31.255.255", "192.168.1.1",
		"fd00::1", "fc00::1", "169.254.169.254", "fe80::1", "0.0.0.0", "0.1.2.3", "::", "224.0.0.1", "239.1.1.1", "ff02::1",
		"ff0e::1", "255.255.255.255", "240.0.0.1", "100.64.0.1", "100.100.100.200", "168.63.129.16", "192.0.0.192",
		"198.18.0.1", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "::ffff:10.0.0.1", "::127.0.0.1", "fec0::1",
		"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "64:ff9b:1::1", "2002:7f00:1::", "2001::1", "100::1", "2001:db8::1"} {
		if outbound.Public(netip.MustParseAddr(a)) {
			t.Errorf("%s counts as public", a)
		}
	}
	for _, a := range []string{"1.1.1.1", "93.184.215.14", "172.32.0.1", "100.128.0.1", "::ffff:8.8.8.8", "2606:4700::1111",
		"2a00:1450:4001::200e", "64:ff9b::808:808"} {
		if !outbound.Public(netip.MustParseAddr(a)) {
			t.Errorf("%s does not count as public", a)
		}
	}
}

func TestParse(t *testing.T) {
	p, err := outbound.Parse(" 10.1.0.0/16, 192.168.0.7 ,Siem.Internal., *.svc.cluster.local", "fd00::/8")
	if err != nil {
		t.Fatal(err)
	}
	for a, want := range map[string]bool{"10.1.2.3": true, "::ffff:10.1.2.3": true, "10.2.0.1": false, "192.168.0.7": true,
		"192.168.0.8": false, "fd00::5": true, "127.0.0.1": false} {
		if got := p.Allowed(netip.MustParseAddr(a)); got != want {
			t.Errorf("Allowed(%s) = %v", a, got)
		}
	}
	for u, ok := range map[string]bool{"https://siem.internal/x": true, "https://SIEM.INTERNAL./x": true,
		"https://a.b.svc.cluster.local/x": true, "https://10.1.0.9/": true, "https://10.9.0.9/": false,
		"https://evilsvc.cluster.local.invalid/": false, "https://localhost/": false, "ftp://siem.internal/": false} {
		if err := p.CheckURL(context.Background(), u); (err == nil) != ok {
			t.Errorf("CheckURL(%s) = %v", u, err)
		}
	}
	for _, bad := range []string{"10.0.0.0/33", "*", "http://x", "a b", "10.0.0", "*.1"} {
		if _, err := outbound.Parse(bad); err == nil {
			t.Errorf("Parse(%q) accepted", bad)
		}
	}
	dev, err := outbound.Parse(outbound.Development)
	if err != nil || !dev.Allowed(netip.MustParseAddr("127.0.0.1")) || !dev.Allowed(netip.MustParseAddr("172.18.0.3")) ||
		dev.Allowed(netip.MustParseAddr("169.254.169.254")) {
		t.Fatalf("development policy: %v", err)
	}
}

func TestClient(t *testing.T) {
	var hits, followed int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/followed" {
			followed++
		}
		http.Redirect(w, r, "/followed", http.StatusFound)
	}))
	defer srv.Close()
	byName := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)

	var strict outbound.Policy
	for _, u := range []string{srv.URL, byName} {
		if _, err := strict.Client(time.Second).Get(u); !errors.Is(err, outbound.ErrRefused) {
			t.Fatalf("%s: %v", u, err)
		}
	}
	if hits != 0 {
		t.Fatal("a refused address was reached")
	}
	// the proxy environment must not carry a request past the check
	t.Setenv("HTTP_PROXY", srv.URL)
	if _, err := strict.Client(time.Second).Get("http://10.255.255.1/"); !errors.Is(err, outbound.ErrRefused) || hits != 0 {
		t.Fatalf("through a proxy: %v, %d hits", err, hits)
	}
	for _, allow := range []string{"127.0.0.1", "localhost"} {
		p, err := outbound.Parse(allow)
		if err != nil {
			t.Fatal(err)
		}
		u := srv.URL
		if allow == "localhost" {
			u = byName
		}
		res, err := p.Client(5 * time.Second).Get(u)
		if err != nil {
			t.Fatalf("%s allowed: %v", allow, err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusFound || followed != 0 {
			t.Fatalf("redirect: %d, followed %d", res.StatusCode, followed)
		}
	}
}
