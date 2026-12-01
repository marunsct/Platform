// SPDX-License-Identifier: Apache-2.0

package mail

import (
	"bufio"
	"context"
	"encoding/base64"
	"net"
	"strings"
	"testing"
)

// scriptedSMTP serves one connection: it advertises ext and answers commands starting with a key of refuse with that
// reply. Commands received are sent on the channel when the connection ends.
func scriptedSMTP(t *testing.T, ext []string, refuse map[string]string) (string, <-chan []string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	out := make(chan []string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var got []string
		defer func() { out <- got }()
		r := bufio.NewReader(conn)
		say := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
		say("220 fake ESMTP")
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if inData {
				if line == "." {
					inData = false
					if reply, ok := refuse["."]; ok {
						say(reply)
					} else {
						say("250 queued")
					}
				}
				continue
			}
			got = append(got, line)
			cmd := strings.ToUpper(strings.Fields(line + " x")[0])
			if reply, ok := refuse[cmd]; ok {
				say(reply)
				continue
			}
			switch cmd {
			case "EHLO":
				say("250-fake") // the first line names the server
				for _, e := range ext {
					say("250-" + e)
				}
				say("250 HELP")
			case "AUTH":
				say("235 ok")
			case "DATA":
				inData = true
				say("354 go ahead")
			case "QUIT":
				say("421 closing") // a refused QUIT after the message was accepted
				return
			default:
				say("250 ok")
			}
		}
	}()
	return ln.Addr().String(), out
}

func TestSMTPAuthenticatesAndIgnoresQuit(t *testing.T) {
	addr, got := scriptedSMTP(t, []string{"AUTH PLAIN"}, nil)
	s := SMTP{Addr: addr, From: "no-reply@matura.test", User: "mailer", Password: "pw", Security: SecurityNone}
	if err := s.Send(context.Background(), "bob@x.test", "Grüße", "hi"); err != nil {
		t.Fatalf("an accepted message must not be reported as failed (it would be sent twice): %v", err)
	}
	cmds := strings.Join(<-got, "\n")
	for _, want := range []string{"AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00mailer\x00pw")),
		"MAIL FROM:<no-reply@matura.test>", "RCPT TO:<bob@x.test>"} {
		if !strings.Contains(cmds, want) {
			t.Errorf("commands lack %q:\n%s", want, cmds)
		}
	}
}

// TestSMTPReportsRefusals: every refusal reaches the caller, so the message is retried and not marked sent.
func TestSMTPReportsRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		ext    []string
		refuse map[string]string
		user   string
		want   string
	}{
		"hello":     {refuse: map[string]string{"EHLO": "554 go away", "HELO": "554 go away"}, want: "go away"},
		"no auth":   {user: "mailer", want: "doesn't support AUTH"},
		"bad auth":  {ext: []string{"AUTH PLAIN"}, user: "mailer", refuse: map[string]string{"AUTH": "535 bad credentials"}, want: "bad credentials"},
		"starttls":  {ext: []string{"STARTTLS"}, refuse: map[string]string{"STARTTLS": "454 TLS not available"}, want: "TLS not available"},
		"sender":    {refuse: map[string]string{"MAIL": "550 sender refused"}, want: "sender refused"},
		"recipient": {refuse: map[string]string{"RCPT": "550 no such user"}, want: "no such user"},
		"data":      {refuse: map[string]string{"DATA": "554 no"}, want: "554"},
		"message":   {refuse: map[string]string{".": "552 too large"}, want: "too large"},
	} {
		t.Run(name, func(t *testing.T) {
			addr, got := scriptedSMTP(t, c.ext, c.refuse)
			err := SMTP{Addr: addr, From: "no-reply@matura.test", User: c.user, Password: "pw", Security: SecurityNone}.
				Send(context.Background(), "bob@x.test", "hi", "x")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			cmds := strings.Join(<-got, "\n")
			// a failed TLS upgrade or login must not fall back to sending in the clear or unauthenticated
			if (name == "starttls" || name == "no auth" || name == "bad auth") && strings.Contains(cmds, "MAIL FROM") {
				t.Errorf("carried on after the failure:\n%s", cmds)
			}
		})
	}
	for name, s := range map[string]SMTP{
		"address without a port": {Addr: "mail.example.test"},
		"nothing listening":      {Addr: "127.0.0.1:1"},
	} {
		if err := s.Send(context.Background(), "bob@x.test", "hi", "x"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := (SMTP{Addr: "127.0.0.1:1"}).Send(context.Background(), "bob@x.test", "hi\r\nBcc: eve@x.test", "x"); err == nil ||
		!strings.Contains(err.Error(), "line break") {
		t.Errorf("subject injection: %v", err)
	}
}
