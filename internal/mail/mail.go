// SPDX-License-Identifier: Apache-2.0

// Package mail delivers the email outbox (technical specification §5, TS6) over SMTP.
package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/smtp"
	"strings"
	"time"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

const mailerLock = 7351005

// sendTimeout bounds one delivery, from dialling to the server accepting the message.
const sendTimeout = 30 * time.Second

// Sender delivers one message.
type Sender interface {
	Send(ctx context.Context, to, subject, body string) error
}

// SMTP sends through a relay such as Mailpit in development or the organisation's mail server. It upgrades to
// TLS when the server offers STARTTLS; credentials are only sent over TLS (or to localhost), as net/smtp enforces.
// A delivery ends at the context's deadline or after sendTimeout, whichever comes first, so a server that stops
// answering cannot hold the mailer.
type SMTP struct {
	Addr     string // host:port
	From     string
	User     string
	Password string
	// Security is MATURA_SMTP_SECURITY: starttls, tls or none (none does not require TLS). Send does not apply it
	// yet: it upgrades when the server offers STARTTLS, whatever this says.
	Security string
}

func (s SMTP) Send(ctx context.Context, to, subject, body string) error {
	if strings.ContainsAny(to, "\r\n") || strings.ContainsAny(subject, "\r\n") {
		return fmt.Errorf("refusing a header with a line break")
	}
	host, _, err := net.SplitHostPort(s.Addr)
	if err != nil {
		return err
	}
	var auth smtp.Auth
	if s.User != "" {
		auth = smtp.PlainAuth("", s.User, s.Password, host)
	}
	domain := s.From[strings.LastIndexByte(s.From, '@')+1:]
	msg := "From: " + s.From + "\r\n" +
		"To: " + to + "\r\n" +
		"Subject: " + mime.QEncoding.Encode("utf-8", subject) + "\r\n" +
		"Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n" +
		"Message-ID: <" + ids.New().String() + "@" + domain + ">\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: 8bit\r\n\r\n" +
		strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n")
	return s.deliver(ctx, host, auth, to, []byte(msg))
}

// deliver is smtp.SendMail on a connection that ends with ctx.
func (s SMTP) deliver(ctx context.Context, host string, auth smtp.Auth, to string, msg []byte) (err error) {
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
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() }) // cancellation, such as shutdown
	defer stop()
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	if err := c.Hello("localhost"); err != nil {
		return err
	}
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if auth != nil {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("smtp: server doesn't support AUTH")
		}
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(s.From); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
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
}

func (m *Mailer) defaults() {
	if m.Interval == 0 {
		m.Interval = 2 * time.Second
	}
	if m.Log == nil {
		m.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
}

// Run loops until ctx ends, taking over when the active replica goes away.
func (m *Mailer) Run(ctx context.Context) {
	m.defaults()
	for ctx.Err() == nil {
		lctx, release, ok, err := m.Store.TryLeader(ctx, mailerLock)
		if err != nil && ctx.Err() == nil {
			m.Log.Warn("mailer: leader check failed", "err", err)
		}
		if ok {
			for lctx.Err() == nil {
				if _, err := m.Round(lctx); err != nil && lctx.Err() == nil {
					m.Log.Warn("mailer round failed", "err", err)
				}
				select {
				case <-lctx.Done():
				case <-time.After(m.Interval):
				}
			}
			release()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// Round sends every message that is due and returns how many were sent (tests call it directly).
func (m *Mailer) Round(ctx context.Context) (int, error) {
	m.defaults()
	due, err := m.Store.DueEmails(ctx, 50)
	if err != nil {
		return 0, err
	}
	sent := 0
	for _, e := range due {
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := m.Sender.Send(sctx, e.To, e.Subject, e.Body)
		cancel()
		if err != nil {
			m.Log.Warn("email not sent", "id", e.ID, "attempt", e.Attempts+1, "err", err)
			if err := m.Store.EmailFailed(ctx, e.ID, e.Attempts, err.Error()); err != nil {
				return sent, err
			}
			continue
		}
		// the server has the message: record it even when maturad is stopping, or the next leader sends it again
		if err := m.Store.EmailSent(context.WithoutCancel(ctx), e.ID); err != nil {
			return sent, err
		}
		sent++
	}
	return sent, nil
}
