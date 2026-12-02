// SPDX-License-Identifier: Apache-2.0

// Package outbound is how maturad reaches URLs that tenants supply (audit streaming destinations, their own key
// services, single sign-on metadata): it refuses to dial anything but public addresses, follows no redirects and
// uses no proxy (technical specification §9.5). The operator opens private targets with MATURA_OUTBOUND_ALLOW.
package outbound

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// ErrRefused: the address is not public and the operator has not allowed it.
var ErrRefused = errors.New("refused to connect to a non-public address")

// Development opens the loopback and private ranges, where a development installation's receivers live. Link-local
// addresses (cloud metadata services) stay refused.
const Development = "127.0.0.0/8,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,fc00::/7"

// Policy says which targets may be reached. The zero value allows public addresses only.
type Policy struct {
	prefixes []netip.Prefix
	hosts    []string // lower case: a host name, or *.suffix
}

var hostRE = regexp.MustCompile(`^(\*\.)?[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?)*$`)

// Parse reads comma-separated entries that may be reached although they are not public: CIDR ranges, addresses,
// host names and *.suffix patterns. A host name entry trusts whatever the name resolves to.
func Parse(entries ...string) (Policy, error) {
	var p Policy
	for _, raw := range strings.Split(strings.Join(entries, ","), ",") {
		e := normalHost(strings.TrimSpace(raw))
		if e == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(e); err == nil {
			p.prefixes = append(p.prefixes, prefix.Masked())
		} else if a, err := netip.ParseAddr(e); err == nil && a.Zone() == "" {
			a = a.Unmap()
			p.prefixes = append(p.prefixes, netip.PrefixFrom(a, a.BitLen()))
		} else if hostRE.MatchString(e) && strings.Trim(e, "*.0123456789") != "" {
			p.hosts = append(p.hosts, e)
		} else {
			return Policy{}, fmt.Errorf("%q is not an address, CIDR range, host name or *.suffix", strings.TrimSpace(raw))
		}
	}
	return p, nil
}

func normalHost(h string) string { return strings.TrimSuffix(strings.ToLower(h), ".") }

// special are the ranges that are not public although netip counts them as global unicast.
var special = prefixes(
	"0.0.0.0/8",        // "this network"
	"100.64.0.0/10",    // carrier-grade NAT; also some clouds' metadata services
	"168.63.129.16/32", // Azure's platform endpoint inside every virtual machine
	"192.0.0.0/24",     // IETF protocol assignments
	"192.0.2.0/24",     // documentation
	"192.88.99.0/24",   // 6to4 relays
	"198.18.0.0/15",    // benchmarking
	"198.51.100.0/24",  // documentation
	"203.0.113.0/24",   // documentation
	"240.0.0.0/4",      // reserved, and broadcast
	"2001::/23",        // IETF protocol assignments, Teredo among them
	"2001:db8::/32",    // documentation
	"2002::/16",        // 6to4, which carries an IPv4 address
	"3fff::/20",        // documentation
)

var (
	globalIPv6 = netip.MustParsePrefix("2000::/3")
	nat64      = netip.MustParsePrefix("64:ff9b::/96")
)

func prefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(s))
	for i, v := range s {
		out[i] = netip.MustParsePrefix(v)
	}
	return out
}

// Public says whether a is an address on the public internet.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.Zone() != "" || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false // loopback, link-local, unspecified, multicast and private addresses
	}
	if a.Is6() {
		if nat64.Contains(a) { // an IPv6-only network reaching an IPv4 address: judge that one
			b := a.As16()
			return Public(netip.AddrFrom4([4]byte(b[12:])))
		}
		if !globalIPv6.Contains(a) {
			return false
		}
	}
	return !slices.ContainsFunc(special, func(p netip.Prefix) bool { return p.Contains(a) })
}

// Allowed says whether a may be dialled: it is public, or in an allowed range.
func (p Policy) Allowed(a netip.Addr) bool {
	a = a.Unmap()
	return Public(a) || slices.ContainsFunc(p.prefixes, func(x netip.Prefix) bool { return x.Contains(a) })
}

func (p Policy) allowedHost(host string) bool {
	host = normalHost(host)
	return slices.ContainsFunc(p.hosts, func(h string) bool {
		if suffix, ok := strings.CutPrefix(h, "*"); ok {
			return strings.HasSuffix(host, suffix)
		}
		return host == h
	})
}

// control runs for every address a dial tries, after name resolution, so a name cannot resolve to one address when
// checked and another when connected to.
func (p Policy) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !p.Allowed(ap.Addr()) {
		return fmt.Errorf("%w (%s)", ErrRefused, address)
	}
	return nil
}

// DialContext dials address (host:port) when the policy allows it.
func (p Policy) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if host, _, err := net.SplitHostPort(address); err != nil || !p.allowedHost(host) {
		d.Control = p.control
	}
	return d.DialContext(ctx, network, address)
}

// Client is an HTTP client for tenant-supplied URLs. It ignores the proxy environment (the policy could not see
// past a proxy) and returns redirects as they are.
func (p Policy) Client(timeout time.Duration) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = p.DialContext
	return &http.Client{Timeout: timeout, Transport: t, CheckRedirect: NoRedirect}
}

// NoRedirect makes an http.Client return a redirect instead of following it.
func NoRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// CheckURL refuses a URL whose host is, or resolves to, an address the policy does not allow. It is for URLs another
// service fetches (Keycloak reading single sign-on metadata); what maturad fetches itself goes through Client, which
// checks the address it actually connects to.
func (p Policy) CheckURL(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("%w: not an http(s) URL", ErrRefused)
	}
	host := u.Hostname()
	if p.allowedHost(host) {
		return nil
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if addrs, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host); err != nil {
			return fmt.Errorf("%w: %s does not resolve: %v", ErrRefused, host, err)
		}
	}
	for _, a := range addrs {
		if !p.Allowed(a) {
			return fmt.Errorf("%w (%s is %s)", ErrRefused, host, a)
		}
	}
	return nil
}
