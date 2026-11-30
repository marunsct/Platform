// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/marunsct/Platform/internal/outbound"
)

// The rules for the address a model is reached at (docs/review/2026-11-29-assistant.md §11.4).
//
// The base URL is the operator's own setting: only an operator, with the operator role and a second factor, sets it
// on the model configuration page, never a tenant. A local model lives on a private, loopback or host address, so
// the tenant SSRF guard (internal/outbound), which allows public addresses only, does not fit. What a stolen or
// careless operator session could still abuse is guarded here:
//
//  1. Syntax: http or https only; no user name or password, query or fragment in the URL; at most 2048 characters.
//  2. Never, for any provider, before or after name resolution and at every connection: cloud metadata and
//     link-local addresses (169.254.0.0/16 with 169.254.169.254, fe80::/10, AWS's fd00:ec2::254, Alibaba's
//     100.100.100.200, Azure's 168.63.129.16), unspecified addresses (0.0.0.0/8, ::), multicast, broadcast and the
//     reserved 240.0.0.0/4, and tunnelling ranges that hide an IPv4 address (6to4 and NAT64 are judged by the
//     address they carry; Teredo is refused). Metadata host names (metadata.google.internal and the like) are
//     refused by name too.
//  3. Plain http only for a local model (openai-compatible), and only when every address the host has is loopback,
//     private (RFC 1918, fc00::/7) or shared (100.64.0.0/10, as on Tailscale): a key never crosses the internet in
//     the clear. Anthropic and OpenAI are always https.
//  4. Public, private and loopback addresses are otherwise allowed, for every provider, so that a gateway or proxy
//     on the operator's network works.
//  5. Redirects are never followed: a 3xx is an error, so a server cannot send the request, and the key in its
//     headers, elsewhere.
//  6. The key is bound to the endpoint it was entered for (Settings, §11.4): changing the provider or the base URL's
//     origin drops the stored key unless a new one is entered, so a changed URL cannot carry the old key away.
//  7. The connection test reports a code and the provider's own error message only, never a response body, so it
//     cannot be used to read internal services.
//  8. Proxies: https requests honour HTTPS_PROXY and NO_PROXY, and the target's host is checked by name before the
//     request goes to the proxy (the proxy's own address is checked at connection); plain http requests to a local
//     model never use a proxy.

// ErrRefusedAddress: the base URL's host is, or resolves to, an address these rules refuse.
var ErrRefusedAddress = errors.New("refused address for a model server")

// metadataHosts are names of cloud metadata services.
var metadataHosts = []string{"metadata.google.internal", "metadata.goog", "metadata", "instance-data",
	"instance-data.ec2.internal", "metadata.azure.internal", "metadata.platformequinix.com"}

var never = prefixes(
	"0.0.0.0/8",          // "this network"
	"169.254.0.0/16",     // link-local: AWS, GCP, Azure, Oracle and DigitalOcean metadata at 169.254.169.254
	"100.100.100.200/32", // Alibaba Cloud metadata
	"168.63.129.16/32",   // Azure's platform endpoint inside every virtual machine
	"192.0.0.0/24",       // IETF protocol assignments (some clouds' metadata)
	"224.0.0.0/4",        // multicast
	"240.0.0.0/4",        // reserved, and 255.255.255.255
	"::/128",             // unspecified
	"fe80::/10",          // link-local
	"fec0::/10",          // site-local, deprecated
	"ff00::/8",           // multicast
	"fd00:ec2::254/128",  // AWS metadata over IPv6
	"2001::/32",          // Teredo, which tunnels an IPv4 address
)

// nonPublic are the ranges plain http may reach: where a local model lives.
var nonPublic = prefixes("127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7",
	"100.64.0.0/10")

var (
	sixToFour = netip.MustParsePrefix("2002::/16")
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
)

func prefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(s))
	for i, v := range s {
		out[i] = netip.MustParsePrefix(v)
	}
	return out
}

// carried returns the IPv4 address a 6to4 or NAT64 address carries, or a itself.
func carried(a netip.Addr) netip.Addr {
	a = a.Unmap()
	if a.Is6() {
		b := a.As16()
		switch {
		case nat64.Contains(a):
			return netip.AddrFrom4([4]byte(b[12:]))
		case sixToFour.Contains(a):
			return netip.AddrFrom4([4]byte(b[2:6]))
		}
	}
	return a
}

// NeverAllowed says whether a is refused for every provider.
func NeverAllowed(a netip.Addr) bool {
	a = carried(a)
	return !a.IsValid() || a.Zone() != "" || slices.ContainsFunc(never, func(p netip.Prefix) bool { return p.Contains(a) })
}

// NonPublic says whether a is loopback, private or shared: an address a local model may have.
func NonPublic(a netip.Addr) bool {
	a = carried(a)
	return slices.ContainsFunc(nonPublic, func(p netip.Prefix) bool { return p.Contains(a) })
}

// allowedAddr applies rules 2 to 4 to one address for a URL scheme.
func allowedAddr(scheme string, a netip.Addr) error {
	switch {
	case NeverAllowed(a):
		return fmt.Errorf("%w: %s is a metadata, link-local, multicast or reserved address", ErrRefusedAddress, a)
	case scheme == "http" && !NonPublic(a):
		return fmt.Errorf("%w: plain http only reaches loopback and private addresses, and %s is public: use https", ErrRefusedAddress, a)
	}
	return nil
}

// ParseBaseURL checks a base URL's syntax for a provider (rule 1, the scheme part of rule 3, metadata names, and
// a literal address against rules 2 and 3). It does not resolve names.
func ParseBaseURL(kind Kind, raw string) (*url.URL, error) {
	bad := func(msg string) error { return &ConfigError{"base_url", msg} }
	if len(raw) > MaxBaseURLLength {
		return nil, bad("too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return nil, bad("not an address such as https://models.example.com/v1")
	}
	switch {
	case u.Scheme != "https" && u.Scheme != "http":
		return nil, bad("use http or https")
	case u.Scheme == "http" && kind != Local && kind != Fake:
		return nil, bad("Anthropic and OpenAI are reached over https only")
	case u.User != nil:
		return nil, bad("put the key in the API key field, not in the address")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return nil, bad("no query or fragment")
	}
	if p := u.Port(); p != "" {
		var n int
		if _, err := fmt.Sscan(p, &n); err != nil || n < 1 || n > 65535 {
			return nil, bad("not a port")
		}
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if slices.Contains(metadataHosts, host) {
		return nil, &ConfigError{"base_url", fmt.Sprintf("%s is a cloud metadata service", host)}
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if err := allowedAddr(u.Scheme, a); err != nil {
			return nil, &ConfigError{"base_url", err.Error()}
		}
	}
	return u, nil
}

// CheckBaseURL is ParseBaseURL without the parsed URL.
func CheckBaseURL(kind Kind, raw string) error {
	_, err := ParseBaseURL(kind, raw)
	return err
}

// Resolver looks names up; net.DefaultResolver is one.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Reach resolves the base URL's host and checks every address against the rules, for the model configuration
// page's feedback and the connection test. It returns whether every address is non-public, which makes the
// assistant start on in organisations by default (owner decision A2).
func Reach(ctx context.Context, c Config, r Resolver) (local bool, err error) {
	c = c.WithDefaults()
	u, err := ParseBaseURL(c.Kind, c.Endpoint())
	if err != nil {
		return false, err
	}
	addrs, err := resolve(ctx, r, u.Hostname())
	if err != nil {
		return false, err
	}
	local = true
	for _, a := range addrs {
		if err := allowedAddr(u.Scheme, a); err != nil {
			return false, err
		}
		local = local && NonPublic(a)
	}
	return local, nil
}

func resolve(ctx context.Context, r Resolver, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	if r == nil {
		r = net.DefaultResolver
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, &Error{Code: CodeUnreachable, Message: "the host name does not resolve", err: err}
	}
	if len(addrs) == 0 {
		return nil, &Error{Code: CodeUnreachable, Message: "the host name has no address"}
	}
	return addrs, nil
}

// guard checks every address a connection is made to, after resolution, so a name cannot resolve to an allowed
// address when checked and a refused one when connected to.
type guard struct{ scheme string }

func (g guard) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w (%s)", ErrRefusedAddress, address)
	}
	return allowedAddr(g.scheme, ap.Addr())
}

// HTTPClient returns the client for one configuration's endpoint: connection and header timeouts, TLS 1.2 or later
// with verification, no redirects, the address rules at every connection, and the proxy behaviour of rule 8. It
// has no overall timeout: streams last as long as the caller's context allows.
func HTTPClient(c Config, r Resolver) (*http.Client, error) {
	c = c.WithDefaults()
	u, err := ParseBaseURL(c.Kind, c.Endpoint())
	if err != nil {
		return nil, err
	}
	g := guard{scheme: u.Scheme}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: g.control}
	t := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: c.HeaderTimeout,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   4,
		ForceAttemptHTTP2:     true,
	}
	if u.Scheme == "https" {
		t.Proxy = func(req *http.Request) (*url.URL, error) {
			p, err := http.ProxyFromEnvironment(req)
			if err != nil || p == nil {
				return p, err
			}
			// the guard sees only the proxy's address: check the target by name first
			addrs, err := resolve(req.Context(), r, req.URL.Hostname())
			if err != nil {
				return nil, err
			}
			for _, a := range addrs {
				if err := allowedAddr(u.Scheme, a); err != nil {
					return nil, err
				}
			}
			return p, nil
		}
	}
	return &http.Client{Transport: t, CheckRedirect: outbound.NoRedirect}, nil
}

// Origin is a URL's scheme, host and port, lower case: what an API key is bound to.
func Origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	return strings.ToLower(u.Scheme) + "://" + net.JoinHostPort(host, port)
}
