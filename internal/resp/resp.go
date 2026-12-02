// SPDX-License-Identifier: Apache-2.0

// Package resp is the little of the Redis serialisation protocol (RESP2) that maturad's Valkey driver needs to
// administer an instance: connect, over TLS when asked, log in, send a command and read its answer. It is not a
// client for applications: no pool, no pipelining, no reconnecting.
package resp

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// Error is an error the server answered with. The connection stays usable.
type Error string

func (e Error) Error() string { return string(e) }

const (
	// timeout bounds a connection attempt and a command whose context has no earlier deadline.
	timeout = 10 * time.Second
	// maxBulk and maxItems bound what an answer may make this process hold; maxDepth how far arrays nest.
	maxBulk  = 64 << 20
	maxItems = 1 << 22
	maxDepth = 8
)

// Conn is one connection. It is not safe for concurrent use. After an error that is not an Error it is closed.
type Conn struct {
	c net.Conn
	r *bufio.Reader
}

// Dial connects to addr (host:port); with a tls configuration the connection is encrypted before anything is sent.
func Dial(ctx context.Context, addr string, config *tls.Config) (*Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var c net.Conn
	var err error
	if config == nil {
		c, err = (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	} else {
		c, err = (&tls.Dialer{Config: config}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	return &Conn{c: c, r: bufio.NewReader(c)}, nil
}

// Close closes the connection.
func (c *Conn) Close() error { return c.c.Close() }

// Send writes one command.
func (c *Conn) Send(ctx context.Context, args ...string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	c.deadline(ctx)
	if _, err := io.WriteString(c.c, b.String()); err != nil {
		c.c.Close()
		return err
	}
	return nil
}

// Receive reads one answer or message: a string, an int64, a []any or nil.
func (c *Conn) Receive(ctx context.Context) (any, error) {
	c.deadline(ctx)
	v, err := c.read(0)
	if err != nil {
		c.c.Close()
		return nil, err
	}
	if e, ok := v.(Error); ok {
		return nil, e
	}
	return v, nil
}

// Do sends one command and reads its answer.
func (c *Conn) Do(ctx context.Context, args ...string) (any, error) {
	if err := c.Send(ctx, args...); err != nil {
		return nil, err
	}
	return c.Receive(ctx)
}

// String is Do for a command that answers with a string; a nil answer is "".
func (c *Conn) String(ctx context.Context, args ...string) (string, error) {
	v, err := c.Do(ctx, args...)
	if err != nil || v == nil {
		return "", err
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s answered %T, not a string", args[0], v)
	}
	return s, nil
}

func (c *Conn) deadline(ctx context.Context) {
	until := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(until) {
		until = d
	}
	_ = c.c.SetDeadline(until) // a connection that cannot take one fails on its next use
}

// line reads up to CRLF. A line is no longer than the reader's buffer: only bulk strings are long.
func (c *Conn) line() (string, error) {
	s, err := c.r.ReadSlice('\n')
	if err != nil {
		return "", err
	}
	if len(s) < 3 || s[len(s)-2] != '\r' {
		return "", errors.New("resp: malformed answer")
	}
	return string(s[:len(s)-2]), nil
}

func (c *Conn) read(depth int) (any, error) {
	l, err := c.line()
	if err != nil {
		return nil, err
	}
	kind, rest := l[0], l[1:]
	switch kind {
	case '+':
		return rest, nil
	case '-':
		return Error(rest), nil
	}
	n, err := strconv.ParseInt(rest, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("resp: malformed answer %q", kind)
	}
	switch kind {
	case ':':
		return n, nil
	case '$':
		if n == -1 {
			return nil, nil
		}
		if n < 0 || n > maxBulk {
			return nil, fmt.Errorf("resp: a string of %d bytes", n)
		}
		b := make([]byte, n+2)
		if _, err := io.ReadFull(c.r, b); err != nil {
			return nil, err
		}
		return string(b[:n]), nil
	case '*':
		if n == -1 {
			return nil, nil
		}
		if n < 0 || n > maxItems || depth >= maxDepth {
			return nil, fmt.Errorf("resp: an array of %d items", n)
		}
		out := make([]any, 0, min(n, 1024))
		for range n {
			v, err := c.read(depth + 1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	return nil, fmt.Errorf("resp: an answer of an unknown kind %q", kind)
}
