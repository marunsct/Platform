// SPDX-License-Identifier: Apache-2.0

// Package lifecycle runs the tenant purger (TS10): tenants whose deletion grace period is over are deleted, and
// tenants whose apps have deleted all their data are marked deleted.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"time"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/outbound"
	"github.com/marunsct/Platform/internal/store"
)

const purgerLock = 7351007

// DefaultUsageRetention is how long usage events are kept when MATURA_USAGE_RETENTION is not set.
const DefaultUsageRetention = 400 * 24 * time.Hour

// CertificateWarning is how long before a SAML signing certificate expires that the tenant's owners are mailed.
const CertificateWarning = 30 * 24 * time.Hour

// Purger moves tenants pending deletion to deleting once purge_after has passed (apps get tenant.deleting and the
// placements retire, so the provisioner drops platform-managed storage once each app confirms), and deleting
// tenants to deleted once every placement is deleted, removing what identifies their people and, in Keycloak, their
// identity provider and the clients of their portal and agents. It also completes overdue access reviews, prunes the email outbox and expired idempotency
// keys, looks up verified domains again every 30 days, mails owners whose SSO signing certificate is about to
// expire, and, hourly, deletes old usage and installation audit events. Every maturad replica runs one; an advisory
// lock makes exactly one of them active.
type Purger struct {
	Store    *store.Store
	Log      *slog.Logger
	Interval time.Duration // between rounds; default 1 minute
	// IdentityProviders is where the identity providers of deleted tenants are removed; nil when Keycloak is not
	// configured.
	IdentityProviders IdentityProviders
	// PortalClients is where the clients of deleted tenants' own portals are removed (portals.go); nil when Keycloak
	// is not configured.
	PortalClients PortalClients
	// AgentClients is where the clients of deleted tenants' agents are removed (agents.go); nil when Keycloak is not
	// configured.
	AgentClients AgentClients
	// Resolver looks up the TXT records of verified domains again; nil: the system's.
	Resolver TXTResolver
	// UsageRetention is how long usage events are kept (MATURA_USAGE_RETENTION); 0: DefaultUsageRetention.
	UsageRetention time.Duration
	// BillingProvider is the provider usage is exported to (MATURA_BILLING_PROVIDER); events it has not had yet are
	// kept. Empty: none.
	BillingProvider string
	// InstallationAuditRetention is how long the installation's own audit events are kept
	// (MATURA_INSTALLATION_AUDIT_RETENTION); 0 keeps them for ever.
	InstallationAuditRetention time.Duration
	// RetentionEvery is how often usage and installation audit retention run; default 1 hour.
	RetentionEvery time.Duration

	lastRetention time.Time
}

// IdentityProviders removes identity providers from Keycloak; removing one that is not there is not an error.
type IdentityProviders interface {
	DeleteIdentityProvider(ctx context.Context, alias string) error
}

// TXTResolver looks up DNS TXT records; *net.Resolver is one.
type TXTResolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

func (p *Purger) defaults() {
	if p.Interval == 0 {
		p.Interval = time.Minute
	}
	if p.Log == nil {
		p.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if p.UsageRetention == 0 {
		p.UsageRetention = DefaultUsageRetention
	}
	if p.RetentionEvery == 0 {
		p.RetentionEvery = time.Hour
	}
	if p.Resolver == nil {
		p.Resolver = net.DefaultResolver
	}
}

// Run loops until ctx ends, taking over when the active replica goes away.
func (p *Purger) Run(ctx context.Context) {
	p.defaults()
	stats.Standing(stats.Purger)
	for ctx.Err() == nil {
		lctx, release, ok, err := p.Store.TryLeader(ctx, purgerLock)
		if err != nil && ctx.Err() == nil {
			p.Log.Warn("purger: leader check failed", "err", err)
		}
		if ok {
			done := stats.Leading(stats.Purger)
			for lctx.Err() == nil {
				_, _, err := p.Round(lctx)
				if lctx.Err() == nil {
					stats.Round(stats.Purger, err)
					if err != nil {
						p.Log.Warn("purger round failed", "err", err)
					}
				}
				select {
				case <-lctx.Done():
				case <-time.After(p.Interval):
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

// Round runs every step once; tests call it directly. A step that fails does not hold up the others, nor does one
// tenant, review or domain that fails hold up the rest of its step: the round goes on and returns the joined errors.
func (p *Purger) Round(ctx context.Context) (purged, finished int, err error) {
	p.defaults()
	var errs []error
	step := func(name string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	purged, err = p.Store.PurgeDueTenants(ctx)
	step("tenants due for deletion", err)
	if purged > 0 {
		p.Log.Info("tenants purged after their grace period", "count", purged)
	}
	finished, err = p.Store.FinishDeletedTenants(ctx)
	step("tenants whose data is deleted", err)
	if time.Since(p.lastRetention) >= p.RetentionEvery { // only left by versions before this one: hourly is enough
		if n, err := p.Store.PurgeDeletedTenantData(ctx); err != nil {
			step("data of tenants deleted earlier", err)
		} else if n > 0 {
			p.Log.Info("data of tenants deleted before this version purged", "count", n)
		}
	}
	step("identity providers of deleted tenants", p.removeIdentityProviders(ctx))
	step("portals of deleted tenants", p.removePortals(ctx))
	step("agents' clients of deleted tenants", p.removeAgentClients(ctx))
	// access reviews past their deadline are completed (un-decided items revoked unless the review keeps them), and the
	// large ones that were completed by hand go on
	if n, err := p.Store.CompleteDueAccessReviews(ctx); err != nil {
		step("access reviews to complete", err)
	} else if n > 0 {
		p.Log.Info("access reviews completed", "count", n)
	}
	_, err = p.Store.PruneEmails(ctx)
	step("email outbox", err)
	_, err = p.Store.PruneIdempotencyKeys(ctx)
	step("idempotency keys", err)
	_, err = p.Store.PruneLaunchChoices(ctx) // what launches recorded, after 12 hours, and used launch tickets
	step("launch choices", err)
	step("domain checks", p.recheckDomains(ctx))
	warned, err := p.Store.WarnExpiringSSOCertificates(ctx, CertificateWarning)
	step("SSO certificate warnings", err)
	for _, w := range warned {
		p.Log.Info("owners told that their SSO signing certificate expires soon", "tenant", w.Slug,
			"expires_at", w.ExpiresAt)
	}
	if time.Since(p.lastRetention) >= p.RetentionEvery {
		step("retention", p.retention(ctx))
		p.lastRetention = time.Now()
	}
	return purged, finished, errors.Join(errs...)
}

// removeIdentityProviders removes from Keycloak the identity provider of each deleted tenant whose connection
// FinishDeletedTenants marked, then the connection. Without Keycloak there is nothing to remove there. A failure is
// tried again next round.
func (p *Purger) removeIdentityProviders(ctx context.Context) error {
	due, err := p.Store.IdentityProvidersToRemove(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range due {
		if p.IdentityProviders != nil {
			if err := p.IdentityProviders.DeleteIdentityProvider(ctx, d.Alias); err != nil {
				errs = append(errs, fmt.Errorf("removing identity provider %s: %w", d.Alias, err))
				continue
			}
		}
		if err := p.Store.IdentityProviderRemoved(ctx, d.TenantID); err != nil {
			errs = append(errs, fmt.Errorf("connection of tenant %s: %w", d.TenantID, err))
			continue
		}
		p.Log.Info("identity provider of a deleted tenant removed", "alias", d.Alias)
	}
	return errors.Join(errs...)
}

// domainRechecksPerRound bounds the DNS lookups of one round.
const domainRechecksPerRound = 10

// recheckDomains looks up the TXT record of verified domains last checked more than 30 days ago. A domain whose
// record is gone stays verified: the check is recorded (last_error) and audited, and the tenant sees it.
func (p *Purger) recheckDomains(ctx context.Context) error {
	due, err := p.Store.DomainsToRecheck(ctx, domainRechecksPerRound)
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range due {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		records, lookupErr := p.Resolver.LookupTXT(lctx, store.DomainChallengePrefix+d.Domain)
		cancel()
		checkErr := ""
		switch {
		case slices.Contains(records, store.DomainChallengeValue+d.Challenge):
		case lookupErr != nil:
			// the organisation's admins read this; the resolver's own words name the installation's servers
			checkErr = "DNS lookup of " + store.DomainChallengePrefix + d.Domain + " failed: " +
				outbound.DNSErrorClass(lookupErr)
		default:
			checkErr = "no TXT record " + store.DomainChallengeValue + "… with this domain's challenge at " +
				store.DomainChallengePrefix + d.Domain
		}
		actx := store.WithActor(ctx, store.Actor{Kind: "system", Email: "domain-check"})
		if _, err := p.Store.RecordDomainCheck(actx, store.Scope{Operator: true}, d.TenantID, d.Domain,
			checkErr); err != nil {
			errs = append(errs, fmt.Errorf("domain %s: %w", d.Domain, err))
			continue
		}
		if checkErr != "" {
			p.Log.Warn("a verified domain's TXT record is gone; it stays verified", "tenant", d.TenantID,
				"domain", d.Domain, "check", checkErr, "err", lookupErr)
		}
	}
	return errors.Join(errs...)
}

// retention deletes usage events older than UsageRetention and, when InstallationAuditRetention is set, the
// installation's audit events older than that. Runs of the data lifecycle (ADR 0012) expire after 90 days, but for
// the evidence of a deletion.
func (p *Purger) retention(ctx context.Context) error {
	var errs []error
	if n, err := p.Store.PruneUsage(ctx, p.UsageRetention, p.BillingProvider); err != nil {
		errs = append(errs, fmt.Errorf("usage: %w", err))
	} else if n > 0 {
		p.Log.Info("usage events past their retention deleted", "count", n)
	}
	if n, err := p.Store.PruneDataRuns(ctx); err != nil {
		errs = append(errs, fmt.Errorf("data runs: %w", err))
	} else if n > 0 {
		p.Log.Info("data runs past their retention deleted", "count", n)
	}
	if _, err := p.Store.PruneApprovals(ctx); err != nil {
		errs = append(errs, fmt.Errorf("approvals: %w", err))
	}
	if p.InstallationAuditRetention > 0 {
		days := int(p.InstallationAuditRetention / (24 * time.Hour))
		if out, err := p.Store.PurgeInstallationAudit(ctx, days); err != nil {
			errs = append(errs, fmt.Errorf("installation audit log: %w", err))
		} else if out.Purged > 0 {
			p.Log.Info("installation audit events past their retention purged", "purged", out.Purged,
				"anchor_seq", out.AnchorSeq)
		}
	}
	return errors.Join(errs...)
}
