// SPDX-License-Identifier: Apache-2.0

package mail

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// testCert is a certificate for 127.0.0.1 and the pool that trusts it.
func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mail.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// relay is a mail server for one connection. With implicit set it speaks TLS from the first byte; with offer it
// offers STARTTLS. It records the commands it got, each marked with whether it came over TLS.
type relay struct {
	addr string
	mu   sync.Mutex
	got  []string
	done chan struct{}
}

func startRelay(t *testing.T, cert tls.Certificate, implicit, offer bool) *relay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	r := &relay{addr: ln.Addr().String(), done: make(chan struct{})}
	config := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	go func() {
		defer close(r.done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		secure := implicit
		if implicit {
			conn = tls.Server(conn, config)
		}
		in := bufio.NewReader(conn)
		say := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
		say("220 fake ESMTP")
		inData := false
		for {
			line, err := in.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if inData {
				if line == "." {
					inData = false
					say("250 queued")
				}
				continue
			}
			cmd := strings.ToUpper(strings.Fields(line + " x")[0])
			r.mu.Lock()
			if secure {
				r.got = append(r.got, "tls "+cmd)
			} else {
				r.got = append(r.got, "clear "+cmd)
			}
			r.mu.Unlock()
			switch cmd {
			case "EHLO":
				say("250-fake")
				if offer && !secure {
					say("250-STARTTLS")
				}
				say("250 AUTH PLAIN")
			case "STARTTLS":
				say("220 go ahead")
				conn = tls.Server(conn, config)
				in, secure = bufio.NewReader(conn), true
			case "AUTH":
				say("235 ok")
			case "DATA":
				inData = true
				say("354 go ahead")
			case "QUIT":
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()
	return r
}

func (r *relay) commands(t *testing.T) []string {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the relay's connection did not end")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.got
}

// TestSMTPSecurityModes: what each setting sends, to servers with and without TLS. Nothing of a message or a login
// goes in clear unless the setting is none.
func TestSMTPSecurityModes(t *testing.T) {
	cert, trusted := testCert(t)
	for _, c := range []struct {
		name            string
		security        string
		implicit, offer bool
		untrusted       bool
		user            string
		want            string // "" for success, else part of the error
		over            string // how the message must have travelled: tls or clear
	}{
		{name: "starttls", security: SecurityStartTLS, offer: true, user: "mailer", over: "tls"},
		{name: "unset is starttls", security: "", offer: true, over: "tls"},
		{name: "starttls not offered", security: SecurityStartTLS, want: "does not offer STARTTLS"},
		{name: "unset, not offered", security: "", want: "does not offer STARTTLS"},
		{name: "starttls, unknown authority", security: SecurityStartTLS, offer: true, untrusted: true, want: "certificate"},
		{name: "tls", security: SecurityTLS, implicit: true, user: "mailer", over: "tls"},
		{name: "tls, unknown authority", security: SecurityTLS, implicit: true, untrusted: true, want: "certificate"},
		{name: "tls to a server that speaks clear", security: SecurityTLS, offer: true, want: "smtp: TLS"},
		{name: "none without TLS", security: SecurityNone, over: "clear"},
		{name: "none uses STARTTLS when offered", security: SecurityNone, offer: true, user: "mailer", over: "tls"},
		{name: "none still verifies", security: SecurityNone, offer: true, untrusted: true, want: "certificate"},
		{name: "unknown setting", security: "ssl", want: "unknown security"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := startRelay(t, cert, c.implicit, c.offer)
			s := SMTP{Addr: r.addr, From: "no-reply@matura.test", User: c.user, Password: "pw", Security: c.security}
			if !c.untrusted {
				s.roots = trusted
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := s.Send(ctx, "bob@example.test", "hi", "the secret link")
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if c.security == "ssl" {
				return // never dialled
			}
			got := r.commands(t)
			if c.want != "" {
				for _, cmd := range got {
					if f := strings.Fields(cmd)[1]; f == "AUTH" || f == "MAIL" || f == "DATA" {
						t.Errorf("sent after a failure to secure the connection: %v", got)
					}
				}
				return
			}
			need := []string{c.over + " MAIL", c.over + " DATA"}
			if c.user != "" {
				need = append(need, c.over+" AUTH")
			}
			for _, n := range need {
				if !slices.Contains(got, n) {
					t.Errorf("no %q in %v", n, got)
				}
			}
		})
	}
}
