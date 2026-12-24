// SPDX-License-Identifier: Apache-2.0

package lifecycle_test

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/lifecycle"
)

type brokenDNS struct{}

func (brokenDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	return nil, &net.DNSError{Err: "server misbehaving", Name: name, Server: "10.96.0.10:53", IsTemporary: true}
}

// TestAFailedLookupNamesNoServer: what an organisation is told about a failed check of its domain says why in general
// words; the resolver's address is in the operator's log only.
func TestAFailedLookupNamesNoServer(t *testing.T) {
	e := newEnv(t)
	id := e.tenant("acme", "o@acme.test")
	e.exec(`INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, last_checked_at, version)
		VALUES ($1, 'acme.test', 'c1', now() - interval '40 days', now() - interval '31 days', 1)`, id)
	var log bytes.Buffer
	p := &lifecycle.Purger{Store: e.st, Resolver: brokenDNS{}, Log: slog.New(slog.NewTextHandler(&log, nil))}
	if _, _, err := p.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM tenant_domain WHERE last_error LIKE '%the resolver did not answer'`); n != 1 {
		t.Error("the domain does not say why its check failed")
	}
	if n := e.count(`SELECT (SELECT count(*) FROM tenant_domain WHERE last_error LIKE '%10.96%')
		+ (SELECT count(*) FROM audit_event WHERE data::text LIKE '%10.96%')`); n != 0 {
		t.Error("the resolver's address is stored")
	}
	if !strings.Contains(log.String(), "10.96.0.10:53") {
		t.Errorf("the log does not name the resolver:\n%s", log.String())
	}
}
