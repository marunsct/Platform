// SPDX-License-Identifier: Apache-2.0

package outbound

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
)

func TestDNSErrorClass(t *testing.T) {
	dns := func(e net.DNSError) error {
		e.Name, e.Server = "_challenge.acme.test", "10.96.0.10:53"
		return fmt.Errorf("lookup: %w", &e)
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{dns(net.DNSError{Err: "no such host", IsNotFound: true}), "no such name"},
		{dns(net.DNSError{Err: "i/o timeout", IsTimeout: true}), "timed out"},
		{context.DeadlineExceeded, "timed out"},
		{dns(net.DNSError{Err: "server misbehaving", IsTemporary: true}), "the resolver did not answer"},
		{errors.New("dial udp 10.96.0.10:53: connection refused"), "the resolver did not answer"},
	} {
		if got := DNSErrorClass(c.err); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}
