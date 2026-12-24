// SPDX-License-Identifier: Apache-2.0

package outbound

import (
	"context"
	"errors"
	"net"
)

// DNSErrorClass says in a few fixed words why a DNS lookup failed: "no such name", "timed out" or "the resolver did
// not answer". It is for what a tenant reads or a record keeps: the error's own text names the resolver that was asked
// and belongs in the log.
func DNSErrorClass(err error) string {
	var dns *net.DNSError
	switch {
	case errors.As(err, &dns) && dns.IsNotFound:
		return "no such name"
	case errors.As(err, &dns) && dns.IsTimeout, errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	return "the resolver did not answer"
}
