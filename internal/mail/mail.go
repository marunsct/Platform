// SPDX-License-Identifier: Apache-2.0

// Package mail delivers the email outbox (technical specification §5, TS6) over SMTP.
package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	netmail "net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/store"
)

const mailerLock = 7351005

// sendTimeout bounds one delivery, from dialling to the server accepting the message.
const sendTimeout = 30 * time.Second

// Sender delivers one message. An error that is no *SendError is taken as a refusal for the time being.
type Sender interface {
	Send(ctx context.Context, to, subject, body string) error
}

// handingOver is a Sender that says when a delivery passes the point from which the message may arrive: it calls
// handover right before the message's text leaves, and sends nothing if that fails. For other senders the Mailer takes
// the start of Send as that point.
type handingOver interface {
	sendHandingOver(ctx context.Context, to, subject, body string, handover func() error) error
}

// Stage is the step of a delivery that failed.
type Stage string

const (
	StageMessage  Stage = "message" // the message itself cannot be sent
	StageDial     Stage = "dial"
	StageTLS      Stage = "tls"
	StageHello    Stage = "hello"
	StageStartTLS Stage = "starttls"
	StageAuth     Stage = "auth"
	StageFrom     Stage = "from"
	StageRcpt     Stage = "rcpt"
	StageData     Stage = "data"
)

// SendError is a delivery that failed, and where.
type SendError struct {
	Stage Stage
	Code  int // the server's reply; 0: it gave none (the connection failed)
	// Unconfirmed: the server has the whole message and its answer was lost, so it may have been delivered
	Unconfirmed bool
	Err         error
}

func (e *SendError) Error() string {
	if e.Unconfirmed {
		return "the mail server got the message but its answer was lost, so it may have been delivered and is not " +
			"sent again: " + e.Err.Error()
	}
	return e.Err.Error()
}

func (e *SendError) Unwrap() error { return e.Err }

// serverAway reports a failure that says nothing about the message: the server cannot be reached, closes the
// connection (also with a 421), or refuses maturad itself.
func (e *SendError) serverAway() bool {
	switch e.Stage {
	case StageMessage:
		return false
	case StageRcpt, StageData:
		return !e.Unconfirmed && (e.Code == 0 || e.Code == 421)
	}
	return true
}

// final reports a refusal of the message that another try would not change.
func (e *SendError) final() bool {
	return e.Stage == StageMessage || (e.Stage == StageRcpt || e.Stage == StageData) && e.Code >= 500
}

// failedAt is err as a *SendError of the stage, with the server's reply code when it gave one.
func failedAt(stage Stage, err error) error {
	e := &SendError{Stage: stage, Err: err}
	var reply *textproto.Error
	if errors.As(err, &reply) {
		e.Code = reply.Code
	}
	return e
}

// How mail travels to the relay (SMTP.Security).
const (
	SecurityStartTLS = "starttls" // STARTTLS is required: nothing is sent to a server that does not offer it
	SecurityTLS      = "tls"      // TLS from the first byte, usually port 465
	SecurityNone     = "none"     // TLS is not required; STARTTLS is still used when the server offers it
)

// SMTP sends through a relay such as Mailpit in development or the organisation's mail server. TLS is as Security
// says, and the server's certificate is verified whenever TLS is used; credentials are only sent over TLS (or to
// localhost), as net/smtp enforces. A delivery ends at the context's deadline or after sendTimeout, whichever comes first, so a server that stops
// answering cannot hold the mailer.
type SMTP struct {
	Addr     string // host:port
	From     string // an address, with or without a display name: Acme ID <no-reply@acme.com>
	Helo     string // the name maturad gives itself (EHLO); default localhost
	User     string
	Password string
	// Security is MATURA_SMTP_SECURITY: SecurityStartTLS (also when empty), SecurityTLS or SecurityNone.
	Security string
	roots    *x509.CertPool // the authorities trusted for the server's certificate; nil: the system's (tests set it)
}

func (s SMTP) Send(ctx context.Context, to, subject, body string) error {
	return s.sendHandingOver(ctx, to, subject, body, func() error { return nil })
}

func (s SMTP) sendHandingOver(ctx context.Context, to, subject, body string, handover func() error) error {
	if strings.ContainsAny(to, "\r\n") || strings.ContainsAny(subject, "\r\n") {
		return failedAt(StageMessage, errors.New("refusing a header with a line break"))
	}
	host, _, err := net.SplitHostPort(s.Addr)
	if err != nil {
		return failedAt(StageDial, err)
	}
	from, err := netmail.ParseAddress(s.From)
	if err != nil {
		return failedAt(StageFrom, fmt.Errorf("the sender %q: %w", s.From, err))
	}
	fromHeader := from.Address
	if from.Name != "" {
		fromHeader = from.String()
	}
	var auth smtp.Auth
	if s.User != "" {
		auth = smtp.PlainAuth("", s.User, s.Password, host)
	}
	domain := from.Address[strings.LastIndexByte(from.Address, '@')+1:]
	msg := "From: " + fromHeader + "\r\n" +
		"To: " + to + "\r\n" +
		"Subject: " + mime.QEncoding.Encode("utf-8", subject) + "\r\n" +
		"Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n" +
		"Message-ID: <" + ids.New().String() + "@" + domain + ">\r\n" +
		"Auto-Submitted: auto-generated\r\n" + // no out-of-office replies
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: 8bit\r\n\r\n" +
		strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n")
	return s.deliver(ctx, host, auth, from.Address, to, []byte(msg), handover)
}

// deliver is smtp.SendMail on a connection that ends with ctx, secured as s.Security says.
// Every error is a *SendError. handover is called when the server is ready for the message's text.
func (s SMTP) deliver(ctx context.Context, host string, auth smtp.Auth, from, to string, msg []byte,
	handover func() error) (err error) {
	stage := StageDial
	unconfirmed := false
	defer func() {
		if err != nil {
			err = failedAt(stage, err)
			err.(*SendError).Unconfirmed = unconfirmed
		}
	}()
	switch s.Security {
	case "", SecurityStartTLS, SecurityTLS, SecurityNone:
	default:
		return fmt.Errorf("smtp: unknown security %q", s.Security)
	}
	tlsConfig := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: s.roots}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = fmt.Errorf("%w: %w", ctx.Err(), err)
		}
	}()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	// cancellation, such as shutdown, closes the network connection; conn is wrapped below when TLS starts at once
	raw := conn
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	if s.Security == SecurityTLS {
		stage = StageTLS
		secured := tls.Client(conn, tlsConfig)
		if err := secured.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("smtp: TLS: %w", err)
		}
		conn = secured // net/smtp sees a TLS connection and sends a login over it
	}
	stage = StageHello
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	helo := s.Helo
	if helo == "" {
		helo = "localhost"
	}
	if err := c.Hello(helo); err != nil {
		return err
	}
	if s.Security != SecurityTLS {
		stage = StageStartTLS
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tlsConfig); err != nil {
				return err
			}
		} else if s.Security != SecurityNone {
			return errors.New("smtp: the server does not offer STARTTLS, so nothing was sent (MATURA_SMTP_SECURITY is " +
				"starttls: use tls for a server that speaks TLS from the first byte)")
		}
	}
	if auth != nil {
		stage = StageAuth
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("smtp: server doesn't support AUTH")
		}
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	stage = StageFrom
	if err := c.Mail(from); err != nil {
		return err
	}
	stage = StageRcpt
	if err := c.Rcpt(to); err != nil {
		return err
	}
	stage = StageData
	w, err := c.Data()
	if err != nil {
		return err
	}
	if err := handover(); err != nil {
		return err // closes the connection inside the message, which the server then discards
	}
	// from here stopping waits for the server's answer, until the deadline: cut off now, nobody could tell whether the
	// message was delivered
	if !stop() {
		return ctx.Err() // stopped already, with nothing of the message sent
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil { // the end of the message, and the server's answer to it
		var reply *textproto.Error
		unconfirmed = !errors.As(err, &reply)
		return err
	}
	_ = c.Quit() // the message is accepted: failing here would send it again
	return nil
}

// Mailer works through the email outbox. Every maturad replica runs one; an advisory lock makes one active.
type Mailer struct {
	Store    *store.Store
	Sender   Sender
	Log      *slog.Logger
	Interval time.Duration // between rounds; default 2 s
	// GiveUp is how long an outage of the mail server may last for a message before it is given up; default 72 h
	GiveUp time.Duration
	Now    func() time.Time // default time.Now (tests set it)

	outages    int       // rounds in a row that ended because the mail server was away
	resume     time.Time // no round before then
	unrecorded []func(context.Context) error
}

// DefaultGiveUp is Mailer.GiveUp unless set.
const DefaultGiveUp = 72 * time.Hour

const (
	// maxPause is the longest the mailer waits before it tries a mail server that was away again.
	maxPause = 15 * time.Minute
	// unconfirmedAfter is when a message handed over without a recorded outcome is taken as lost track of. A mailer that
	// still works on it is done long before (sendTimeout).
	unconfirmedAfter = 4 * sendTimeout
)

func (m *Mailer) defaults() {
	if m.Interval == 0 {
		m.Interval = 2 * time.Second
	}
	if m.GiveUp == 0 {
		m.GiveUp = DefaultGiveUp
	}
	if m.Now == nil {
		m.Now = time.Now
	}
	if m.Log == nil {
		m.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
}

// Run loops until ctx ends, taking over when the active replica goes away.
func (m *Mailer) Run(ctx context.Context) {
	m.defaults()
	stats.Standing(stats.Mailer)
	for ctx.Err() == nil {
		lctx, release, ok, err := m.Store.TryLeader(ctx, mailerLock)
		if err != nil && ctx.Err() == nil {
			m.Log.Warn("mailer: leader check failed", "err", err)
		}
		if ok {
			done := stats.Leading(stats.Mailer)
			for lctx.Err() == nil {
				_, err := m.Round(lctx)
				if lctx.Err() == nil {
					stats.Round(stats.Mailer, err)
					if err != nil {
						m.Log.Warn("mailer round failed", "err", err)
					}
				}
				select {
				case <-lctx.Done():
				case <-time.After(m.Interval):
				}
			}
			done()
			release()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// Round sends the messages that are due and returns how many were sent (tests call it directly). A mail server that is
// away ends the round, and the next ones do nothing for a while: 1, 2, 4 … 15 minutes.
//
// No message is sent twice. It is marked in the database before its text goes to the server (EmailHandover), and the
// mark is taken back only when the server is known not to have taken it. What cannot be known, because the server's
// answer was lost or maturad died before recording it, is given up and not tried again.
func (m *Mailer) Round(ctx context.Context) (int, error) {
	m.defaults()
	if m.Now().Before(m.resume) {
		return 0, nil
	}
	for len(m.unrecorded) > 0 { // outcomes the database did not take earlier
		if err := m.unrecorded[0](ctx); err != nil {
			return 0, err
		}
		m.unrecorded = m.unrecorded[1:]
	}
	if n, err := m.Store.EmailsUnconfirmed(ctx, unconfirmedAfter, "maturad stopped before it recorded the mail "+
		"server's answer, so the message may have been delivered and is not sent again"); err != nil {
		return 0, err
	} else if n > 0 {
		m.Log.Warn("emails given up: they may have been delivered", "count", n)
	}
	due, err := m.Store.DueEmails(ctx, 50)
	if err != nil {
		return 0, err
	}
	sent := 0
	for _, e := range due {
		if ctx.Err() != nil {
			return sent, ctx.Err()
		}
		ok, away, err := m.deliver(ctx, e)
		if ok {
			sent++
			m.outages, m.resume = 0, time.Time{}
		}
		if away || err != nil {
			return sent, err
		}
	}
	return sent, nil
}

// deliver sends one message and records what became of it. away: the mail server was, so the round ends. err: the
// database was.
func (m *Mailer) deliver(ctx context.Context, e store.Email) (sent, away bool, err error) {
	var handed bool        // this mailer marked the message
	var notHanded error    // the database's answer when it could not
	var anotherMailer bool // another one has it (a leader that lost its lock and has not noticed yet)
	handover := func() error {
		ok, err := m.Store.EmailHandover(ctx, e.ID)
		handed, notHanded, anotherMailer = ok, err, err == nil && !ok
		if err == nil && !ok {
			err = errors.New("another mailer has this message")
		}
		return err
	}
	sctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	start := time.Now()
	var failure error
	if s, ok := m.Sender.(handingOver); ok {
		failure = s.sendHandingOver(sctx, e.To, e.Subject, e.Body, handover)
	} else if failure = handover(); failure == nil {
		failure = m.Sender.Send(sctx, e.To, e.Subject, e.Body)
	}
	switch {
	case notHanded != nil:
		return false, false, notHanded
	case anotherMailer:
		return false, false, nil
	case failure == nil:
		stats.Outbound(stats.SMTP, "ok", time.Since(start))
		return true, false, m.record(ctx, func(ctx context.Context) error { return m.Store.EmailSent(ctx, e.ID) })
	case ctx.Err() == nil:
		stats.Outbound(stats.SMTP, "error", time.Since(start))
	}
	reason := failure.Error()
	var at *SendError
	if !errors.As(failure, &at) {
		at = &SendError{}
	}
	switch {
	case at.Unconfirmed || at.final():
		m.Log.Warn("email given up", "id", e.ID, "err", failure)
		return false, false, m.record(ctx, func(ctx context.Context) error {
			return m.Store.EmailGivenUp(ctx, e.ID, handed, reason)
		})
	case ctx.Err() != nil: // maturad is stopping: nothing is wrong with the message or the server
		return false, true, m.record(ctx, func(ctx context.Context) error {
			return m.Store.EmailDeferred(ctx, e.ID, handed, reason, 0)
		})
	case at.Stage != "" && at.serverAway():
		pause := min(time.Minute<<min(m.outages, 4), maxPause)
		m.outages++
		m.resume = m.Now().Add(pause)
		m.Log.Warn("the mail server is away: no email is sent for a while", "id", e.ID, "stage", at.Stage,
			"pause", pause, "err", failure)
		// a little longer than the pause, so that the next round starts with another message: one that makes the server
		// hang up does not hold back the rest
		if err := m.record(ctx, func(ctx context.Context) error {
			return m.Store.EmailDeferred(ctx, e.ID, handed, reason, pause+time.Minute)
		}); err != nil {
			return false, true, err
		}
		n, err := m.Store.EmailsExpired(ctx, m.GiveUp, "the mail server was away for too long: "+reason)
		if n > 0 {
			m.Log.Warn("emails given up: the mail server was away for too long", "count", n, "after", m.GiveUp)
		}
		return false, true, err
	default:
		m.Log.Warn("email not sent", "id", e.ID, "attempt", e.Attempts+1, "err", failure)
		return false, false, m.record(ctx, func(ctx context.Context) error {
			return m.Store.EmailFailed(ctx, e.ID, handed, e.Attempts, reason)
		})
	}
}

// record writes an outcome, also when maturad is stopping. One the database does not take is kept for the next round:
// without it a message that was sent would count as lost track of.
func (m *Mailer) record(ctx context.Context, outcome func(context.Context) error) error {
	err := outcome(context.WithoutCancel(ctx))
	if err != nil {
		m.unrecorded = append(m.unrecorded, outcome)
	}
	return err
}
