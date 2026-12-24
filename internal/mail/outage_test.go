// SPDX-License-Identifier: Apache-2.0

package mail_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/mail"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// relay is a mail server for any number of connections. reply, when it returns something, is what the server answers a
// command with ("." is the end of a message); "drop" closes the connection without an answer.
type relay struct {
	addr string
	mu   sync.Mutex
	got  []string // recipients of the messages received whole, whatever was answered
	// the last EHLO name, MAIL command and message text
	helo, from, text string
	// reply is asked for each command and for "."; to is the recipient so far
	reply func(cmd, to string) string
}

func startRelay(t *testing.T, reply func(cmd, to string) string) *relay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	r := &relay{addr: ln.Addr().String(), reply: reply}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go r.serve(conn)
		}
	}()
	return r
}

func (r *relay) serve(conn net.Conn) {
	defer conn.Close()
	in := bufio.NewReader(conn)
	fmt.Fprint(conn, "220 relay ESMTP\r\n")
	to, inData := "", false
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd := strings.ToUpper(strings.Fields(line + " x")[0])
		answer := "250 ok"
		switch {
		case inData && line != ".":
			r.mu.Lock()
			r.text += line + "\n"
			r.mu.Unlock()
			continue
		case inData:
			cmd, inData = ".", false
			r.mu.Lock()
			r.got = append(r.got, to)
			r.mu.Unlock()
		case cmd == "EHLO":
			r.mu.Lock()
			r.helo = strings.TrimSpace(line[4:])
			r.mu.Unlock()
		case cmd == "MAIL":
			r.mu.Lock()
			r.from = line
			r.mu.Unlock()
		case cmd == "RCPT":
			to = strings.Trim(strings.TrimPrefix(line, "RCPT TO:"), "<>")
		case cmd == "DATA":
			answer = "354 go ahead"
		}
		r.mu.Lock()
		reply := r.reply
		r.mu.Unlock()
		if reply != nil {
			if own := reply(cmd, to); own == "drop" {
				return
			} else if own != "" {
				answer = own
			}
		}
		inData = strings.HasPrefix(answer, "354")
		fmt.Fprint(conn, answer+"\r\n")
	}
}

func (r *relay) answer(reply func(cmd, to string) string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reply = reply
}

func (r *relay) received() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.got, ",")
}

// mailerTo is a mailer as a maturad that just started has: it remembers nothing of earlier rounds.
func mailerTo(pool *pgxpool.Pool, addr string) *mail.Mailer {
	return &mail.Mailer{Store: store.New(pool), Sender: mail.SMTP{Addr: addr, From: "no-reply@matura.test",
		Security: mail.SecurityNone}}
}

// superExec runs SQL as the superuser, on the pool's database.
func superExec(t *testing.T, urls testdb.URLs, sql string) {
	t.Helper()
	pool, err := pgxpool.New(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
}

// TestMailOutlivesAnOutage: whatever a mail server that is down, or refuses maturad itself, does to a round, the
// messages keep their bodies, use up no attempt, and each goes out once when it is back.
func TestMailOutlivesAnOutage(t *testing.T) {
	refuse := func(at, with string) func(string, string) string {
		return func(cmd, _ string) string {
			if cmd == at {
				return with
			}
			return ""
		}
	}
	for name, down := range map[string]func(string, string) string{
		"not listening":        nil,
		"greeting then drop":   func(string, string) string { return "drop" },
		"sender refused":       refuse("MAIL", "550 5.7.1 not you"),
		"closing at recipient": refuse("RCPT", "421 shutting down"),
		"drop at recipient":    refuse("RCPT", "drop"),
		"drop at data":         refuse("DATA", "drop"),
		"closing after data":   refuse(".", "421 shutting down"),
	} {
		t.Run(name, func(t *testing.T) {
			pool := testdb.New(t)
			queue(t, pool, "a@x.test", "b@x.test", "c@x.test")
			r := startRelay(t, down)
			addr := r.addr
			if down == nil {
				addr = "127.0.0.1:1"
			}
			for range 3 * store.MaxEmailAttempts {
				if _, err := mailerTo(pool, addr).Round(ctx); err != nil {
					t.Fatal(err)
				}
				makeDue(t, pool)
			}
			for _, to := range []string{"a@x.test", "b@x.test", "c@x.test"} {
				if got := read(t, pool, to); got.state != "pending" || got.body == "" || got.attempts != 0 {
					t.Fatalf("%s after the outage: %+v", to, got)
				}
			}
			r.answer(nil)
			r.mu.Lock()
			r.got = nil
			r.mu.Unlock()
			for range 3 {
				if _, err := mailerTo(pool, r.addr).Round(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if got := r.received(); got != "a@x.test,b@x.test,c@x.test" {
				t.Fatalf("sent when it was back: %q, want each once", got)
			}
		})
	}
}

// TestLostAnswerIsNotSentAgain: a mail server that took the whole message and went away before answering may have
// delivered it, so it is not sent a second time.
func TestLostAnswerIsNotSentAgain(t *testing.T) {
	pool := testdb.New(t)
	queue(t, pool, "a@x.test")
	r := startRelay(t, func(cmd, _ string) string {
		if cmd == "." {
			return "drop"
		}
		return ""
	})
	for range 3 {
		if _, err := mailerTo(pool, r.addr).Round(ctx); err != nil {
			t.Fatal(err)
		}
		makeDue(t, pool)
	}
	if got := r.received(); got != "a@x.test" {
		t.Fatalf("the server got %q, want the message once", got)
	}
	if got := read(t, pool, "a@x.test"); got.state != "failed" || got.body != "" ||
		!strings.Contains(got.lastError, "may have been delivered") {
		t.Fatalf("row: %+v", got)
	}
}

// failRecording makes the database refuse to mark a message sent, as when it goes away right after the mail server
// accepted it.
const failRecording = `CREATE FUNCTION no_sent() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	IF NEW.state = 'sent' THEN RAISE EXCEPTION 'database away'; END IF; RETURN NEW; END $$;
	CREATE TRIGGER no_sent BEFORE UPDATE ON email_outbox FOR EACH ROW EXECUTE FUNCTION no_sent()`

// TestDatabaseAwayAfterDelivery: a message whose delivery could not be recorded is not sent again: the mailer that
// sent it records it when the database is back; another one, which cannot know, gives the message up.
func TestDatabaseAwayAfterDelivery(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted=%v", restarted), func(t *testing.T) {
			urls := testdb.NewURLs(t, true)
			pool, err := store.Open(ctx, urls.Runtime)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			r := startRelay(t, nil)
			superExec(t, urls, failRecording)
			queue(t, pool, "a@x.test")
			m := mailerTo(pool, r.addr)
			if _, err := m.Round(ctx); err == nil {
				t.Fatal("a delivery that was not recorded is no error")
			}
			superExec(t, urls, `DROP TRIGGER no_sent ON email_outbox`)
			if restarted {
				m = mailerTo(pool, r.addr)
			}
			for range 3 {
				if _, err := m.Round(ctx); err != nil {
					t.Fatal(err)
				}
				makeDue(t, pool)
			}
			if got := r.received(); got != "a@x.test" {
				t.Fatalf("the server got %q, want the message once", got)
			}
			got := read(t, pool, "a@x.test")
			if !restarted && got.state != "sent" {
				t.Fatalf("not recorded once the database was back: %+v", got)
			}
			if restarted {
				superExec(t, urls, `UPDATE email_outbox SET handed_over_at = now() - interval '1 hour'`)
				if _, err := m.Round(ctx); err != nil {
					t.Fatal(err)
				}
				if got = read(t, pool, "a@x.test"); got.state != "failed" || got.body != "" || r.received() != "a@x.test" {
					t.Fatalf("a delivery nobody can confirm: %+v, server got %q", got, r.received())
				}
			}
		})
	}
}

// TestRefusedRecipient: a permanent refusal of the message ends it at once and holds nothing back; a temporary one is
// tried again.
func TestRefusedRecipient(t *testing.T) {
	pool := testdb.New(t)
	queue(t, pool, "gone@x.test", "later@x.test", "b@x.test")
	r := startRelay(t, func(cmd, to string) string {
		switch {
		case cmd == "RCPT" && to == "gone@x.test":
			return "550 5.1.1 no such user"
		case cmd == "." && to == "later@x.test":
			return "451 try later"
		}
		return ""
	})
	if n, err := mailerTo(pool, r.addr).Round(ctx); err != nil || n != 1 {
		t.Fatalf("sent %d, %v", n, err)
	}
	if got := read(t, pool, "gone@x.test"); got.state != "failed" || got.body != "" || got.attempts != 1 {
		t.Errorf("refused for good: %+v", got)
	}
	if got := read(t, pool, "later@x.test"); got.state != "pending" || got.body == "" || got.attempts != 1 {
		t.Errorf("refused for now: %+v", got)
	}
	r.answer(nil)
	makeDue(t, pool)
	if n, err := mailerTo(pool, r.addr).Round(ctx); err != nil || n != 1 {
		t.Fatalf("the temporary refusal was not tried again: %d, %v", n, err)
	}
}

// TestMailIsFairBetweenOrganisations: one organisation's long queue does not hold up another's only message.
func TestMailIsFairBetweenOrganisations(t *testing.T) {
	pool := testdb.New(t)
	st := store.New(pool)
	owner := ids.New()
	if _, err := st.UpsertUser(ctx, store.UserProfile{ID: owner, Email: "owner@x.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	var tenants []uuid.UUID
	for _, slug := range []string{"acme", "globex"} {
		tn, err := st.CreateTenant(ctx, store.Scope{Operator: true}, store.NewTenant{Slug: slug, Name: slug}, owner)
		if err != nil {
			t.Fatal(err)
		}
		tenants = append(tenants, tn.ID)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO email_outbox (tenant_id, to_address, subject, body_text)
		SELECT $1, 'a' || n || '@acme.test', 's', 'b' FROM generate_series(1, 500) n`, tenants[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO email_outbox (tenant_id, to_address, subject, body_text)
		VALUES ($1, 'only@globex.test', 's', 'b')`, tenants[1]); err != nil {
		t.Fatal(err)
	}
	s := &sender{}
	if _, err := (&mail.Mailer{Store: st, Sender: s}).Round(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.list(), "only@globex.test") || !strings.HasPrefix(s.list(), "a1@acme.test") {
		t.Fatalf("the first round sent %s", s.list())
	}
}

// TestMailerPausesWhileTheServerIsAway: after a failed connection the mailer waits 1, 2, 4 … 15 minutes before the next
// one; a message queued longer than GiveUp ago is then given up, a younger one never is.
func TestMailerPausesWhileTheServerIsAway(t *testing.T) {
	pool := testdb.New(t)
	queue(t, pool, "a@x.test", "b@x.test")
	calls := 0
	down := true
	s := &sender{fail: func(context.Context, string) error {
		if calls++; down {
			return &mail.SendError{Stage: mail.StageDial, Err: errors.New("connection refused")}
		}
		return nil
	}}
	now := time.Now()
	m := &mail.Mailer{Store: store.New(pool), Sender: s, Now: func() time.Time { return now }}
	round := func() {
		t.Helper()
		makeDue(t, pool)
		if _, err := m.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	round()
	for i, pause := range []time.Duration{1, 2, 4, 8, 15, 15} {
		now = now.Add(pause*time.Minute - time.Second)
		if round(); calls != i+1 {
			t.Fatalf("pause %d: tried after less than %d minutes", i, pause)
		}
		now = now.Add(time.Second)
		if round(); calls != i+2 {
			t.Fatalf("pause %d: %d calls after %d minutes, want one more", i, calls, pause)
		}
	}
	if err := pgxExec(pool, `UPDATE email_outbox SET created_at = now() - interval '73 hours' WHERE to_address = 'a@x.test'`); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * time.Minute)
	round()
	if r := read(t, pool, "a@x.test"); r.state != "failed" || r.body != "" || !strings.Contains(r.lastError, "too long") {
		t.Errorf("queued 73 hours ago: %+v", r)
	}
	if r := read(t, pool, "b@x.test"); r.state != "pending" || r.body == "" || r.attempts != 0 {
		t.Errorf("queued just now: %+v", r)
	}
	down = false
	now = now.Add(15 * time.Minute)
	if round(); s.list() != "b@x.test" {
		t.Errorf("sent when it was back: %s", s.list())
	}
}

// TestOneBadMessageDoesNotHoldBackTheRest: a message at which the server hangs up is tried after the others.
func TestOneBadMessageDoesNotHoldBackTheRest(t *testing.T) {
	pool := testdb.New(t)
	queue(t, pool, "bad@x.test", "b@x.test", "c@x.test")
	r := startRelay(t, func(cmd, to string) string {
		if cmd == "DATA" && to == "bad@x.test" {
			return "drop"
		}
		return ""
	})
	now := time.Now()
	m := mailerTo(pool, r.addr)
	m.Now = func() time.Time { return now }
	for range 2 {
		if _, err := m.Round(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if got := r.received(); got != "b@x.test,c@x.test" {
		t.Fatalf("sent %q", got)
	}
}

// TestTwoMailersSendOnce: when a leader has not noticed yet that another one took over, a message still goes out once.
func TestTwoMailersSendOnce(t *testing.T) {
	pool := testdb.New(t)
	var to []string
	for i := range 20 {
		to = append(to, fmt.Sprintf("m%d@x.test", i))
	}
	queue(t, pool, to...)
	r := startRelay(t, nil)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if _, err := mailerTo(pool, r.addr).Round(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got := strings.Split(r.received(), ",")
	slices.Sort(got)
	slices.Sort(to)
	if !slices.Equal(got, to) {
		t.Fatalf("the server got %v", got)
	}
	for _, a := range to {
		if row := read(t, pool, a); row.state != "sent" {
			t.Fatalf("%s: %+v", a, row)
		}
	}
}

// TestSenderNameAndHello: the sender may have a display name, which is for the header only, and the mailer gives the
// configured name in EHLO.
func TestSenderNameAndHello(t *testing.T) {
	r := startRelay(t, nil)
	s := mail.SMTP{Addr: r.addr, From: "Acme ID <no-reply@acme.test>", Helo: "id.acme.test", Security: mail.SecurityNone}
	if err := s.Send(ctx, "bob@x.test", "hi", "x"); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	helo, from, text := r.helo, r.from, r.text
	r.mu.Unlock()
	if helo != "id.acme.test" || from != "MAIL FROM:<no-reply@acme.test>" {
		t.Errorf("EHLO %q, %q", helo, from)
	}
	for _, want := range []string{"From: \"Acme ID\" <no-reply@acme.test>\n", "@acme.test>\n", "Auto-Submitted: auto-generated\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("the message lacks %q:\n%s", want, text)
		}
	}
}
