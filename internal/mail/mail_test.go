// SPDX-License-Identifier: Apache-2.0

package mail

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// fakeSMTP accepts one message and returns what the client sent.
func fakeSMTP(t *testing.T) (addr string, got <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	out := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r, w := bufio.NewReader(conn), bufio.NewWriter(conn)
		say := func(s string) { w.WriteString(s + "\r\n"); w.Flush() } //nolint:errcheck
		say("220 fake ESMTP")
		var data strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					say("250 queued")
					continue
				}
				data.WriteString(line)
				continue
			}
			switch cmd := strings.ToUpper(strings.Fields(line)[0]); cmd {
			case "EHLO", "HELO", "MAIL", "RCPT", "RSET", "NOOP":
				say("250 ok")
			case "DATA":
				inData = true
				say("354 go ahead")
			case "QUIT":
				say("221 bye")
				out <- data.String()
				return
			default:
				say("502 not implemented")
			}
		}
	}()
	return ln.Addr().String(), out
}

func TestSMTPSend(t *testing.T) {
	addr, got := fakeSMTP(t)
	s := SMTP{Addr: addr, From: "no-reply@matura.test", Security: SecurityNone}
	if err := s.Send(context.Background(), "bob@example.test", "Alice invited you to Acme", "Hello,\nAccept: https://x/?token=abc\n"); err != nil {
		t.Fatal(err)
	}
	msg := <-got
	for _, want := range []string{"From: no-reply@matura.test\r\n", "To: bob@example.test\r\n",
		"Subject: Alice invited you to Acme\r\n", "Content-Type: text/plain; charset=utf-8\r\n",
		"Message-ID: <", "@matura.test>\r\n", "\r\n\r\nHello,\r\nAccept: https://x/?token=abc\r\n"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
}

func TestSMTPRefusesHeaderInjection(t *testing.T) {
	s := SMTP{Addr: "127.0.0.1:1", From: "no-reply@matura.test", Security: SecurityNone}
	if err := s.Send(context.Background(), "bob@example.test\r\nBcc: eve@example.test", "hi", "x"); err == nil {
		t.Fatal("a recipient with a line break was accepted")
	}
}

// stalledSMTP answers the first `answers` lines like a server and then says nothing, keeping the connection open.
func stalledSMTP(t *testing.T, answers int) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done); ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				r := bufio.NewReader(conn)
				for i := range answers {
					if i > 0 {
						if _, err := r.ReadString('\n'); err != nil {
							return
						}
					}
					reply := "250 ok\r\n"
					if i == 0 {
						reply = "220 fake ESMTP\r\n"
					}
					if _, err := conn.Write([]byte(reply)); err != nil {
						return
					}
				}
				<-done
			}()
		}
	}()
	return ln.Addr().String()
}

// TestSMTPStalledServer: a server that stops answering, at any point, cannot hold Send past its context's deadline,
// its own timeout, or the context being cancelled (shutdown).
func TestSMTPStalledServer(t *testing.T) {
	send := func(t *testing.T, ctx context.Context, s SMTP) {
		t.Helper()
		out := make(chan error, 1)
		go func() { out <- s.Send(ctx, "bob@example.test", "hi", "x") }()
		select {
		case err := <-out:
			if err == nil {
				t.Fatal("a stalled delivery succeeded")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Send did not return from a stalled server")
		}
	}
	for name, answers := range map[string]int{"no greeting": 0, "after the greeting": 1, "mid session": 3} {
		t.Run(name, func(t *testing.T) {
			s := SMTP{Addr: stalledSMTP(t, answers), From: "no-reply@matura.test", Security: SecurityNone}
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			send(t, ctx, s)
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(200*time.Millisecond, cancel)
		send(t, ctx, SMTP{Addr: stalledSMTP(t, 0), From: "no-reply@matura.test", Security: SecurityNone})
	})
}
