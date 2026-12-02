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
	"net/smtp"
	"strings"
	"time"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/store"
)

const mailerLock = 7351005

// sendTimeout bounds one delivery, from dialling to the server accepting the message.
const sendTimeout = 30 * time.Second

// Sender delivers one message.
type Sender interface {
	Send(ctx context.Context, to, subject, body string) error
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
	From     string
	User     string
	Password string
	// Security is MATURA_SMTP_SECURITY: SecurityStartTLS (also when empty), SecurityTLS or SecurityNone.
	Security string
	roots    *x509.CertPool // the authorities trusted for the server's certificate; nil: the system's (tests set it)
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

// deliver is smtp.SendMail on a connection that ends with ctx, secured as s.Security says.
func (s SMTP) deliver(ctx context.Context, host string, auth smtp.Auth, to string, msg []byte) (err error) {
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
		secured := tls.Client(conn, tlsConfig)
		if err := secured.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("smtp: TLS: %w", err)
		}
		conn = secured // net/smtp sees a TLS connection and sends a login over it
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	if err := c.Hello("localhost"); err != nil {
		return err
	}
	if s.Security != SecurityTLS {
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
		start := time.Now()
		err := m.Sender.Send(sctx, e.To, e.Subject, e.Body)
		cancel()
		switch {
		case err == nil:
			stats.Outbound(stats.SMTP, "ok", time.Since(start))
		case ctx.Err() == nil:
			stats.Outbound(stats.SMTP, "error", time.Since(start))
		}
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
