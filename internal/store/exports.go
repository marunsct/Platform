// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// Tenant data export (technical specification §14.1).

var (
	// MaxExportBytes caps a tenant export bundle; a larger one fails and the audit log can be exported on its own.
	MaxExportBytes = 64 << 20
	// ExportTTL is how long a ready bundle can be downloaded before the worker clears it.
	ExportTTL = 24 * time.Hour
	// MaxExportAttempts is how often an export is started before it is given up on.
	MaxExportAttempts = 3
	// ErrExportExpired is a bundle that was cleared.
	ErrExportExpired = errors.New("this export has expired; start a new one")
	// ErrExportTooLarge is a bundle over MaxExportBytes; its message is safe to show.
	ErrExportTooLarge = errors.New("the export is too large")
)

func exportTooLarge() error {
	return fmt.Errorf("%w: it is more than the %d bytes allowed; export the audit log separately "+
		"(GET /v1/tenants/{tid}/audit/export)", ErrExportTooLarge, MaxExportBytes)
}

// ExportFormat names the bundle's layout; it changes only incompatibly.
const ExportFormat = "matura.tenant-export/v1"

type TenantExport struct {
	ID          uuid.UUID  `json:"id"`
	TenantID    uuid.UUID  `json:"tenant_id"`
	RequestedBy *uuid.UUID `json:"requested_by"`
	State       string     `json:"state"` // queued, running, ready, failed, expired
	SizeBytes   *int64     `json:"size_bytes"`
	SHA256      *string    `json:"sha256"`
	Error       *string    `json:"error"`
	CreatedAt   time.Time  `json:"created_at"`
	FinishedAt  *time.Time `json:"finished_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
	Attempts    int        `json:"-"` // how often a worker has started it
}

const exportCols = `id, tenant_id, requested_by, state, size_bytes, sha256, error, created_at, finished_at, expires_at, attempts`

func scanExport(row pgx.Row) (TenantExport, error) {
	var e TenantExport
	var sum []byte
	err := row.Scan(&e.ID, &e.TenantID, &e.RequestedBy, &e.State, &e.SizeBytes, &sum, &e.Error, &e.CreatedAt,
		&e.FinishedAt, &e.ExpiresAt, &e.Attempts)
	if len(sum) > 0 {
		h := hex.EncodeToString(sum)
		e.SHA256 = &h
	}
	return e, mapErr(err)
}

func exportTarget(e TenantExport) string {
	return "tenants/" + e.TenantID.String() + "/exports/" + e.ID.String()
}

// CreateExport queues an export of the tenant's data. One runs at a time per tenant.
func (s *Store) CreateExport(ctx context.Context, sc Scope, tenantID uuid.UUID) (TenantExport, error) {
	var out TenantExport
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var by any
		if sc.UserID != uuid.Nil {
			by = sc.UserID
		}
		var err error
		out, err = scanExport(tx.QueryRow(ctx, `INSERT INTO tenant_export (id, tenant_id, requested_by, state)
			VALUES ($1, $2, $3, 'queued') RETURNING `+exportCols, ids.New(), tenantID, by))
		if errors.Is(err, ErrConflict) {
			return fmt.Errorf("%w: an export of this tenant is already in progress", ErrConflict)
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "tenant_export.requested", exportTarget(out), out)
	})
	return out, err
}

// ListExports lists a tenant's exports, newest first, a page at a time (the list convention, paging.go).
func (s *Store) ListExports(ctx context.Context, sc Scope, tenantID uuid.UUID, p Page) (out []TenantExport, next string, err error) {
	after, err := p.after("exports", "tu")
	if err != nil {
		return nil, "", err
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+exportCols+` FROM tenant_export WHERE tenant_id = $1
				AND ($2 OR (created_at, id) < ($3, $4::uuid))
			ORDER BY created_at DESC, id DESC LIMIT $5`, tenantID, after == nil, timeOr(keyAt(after, 0)),
			uuidOr(keyAt(after, 1)), p.Size()+1)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (TenantExport, error) { return scanExport(r) })
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, p, "exports", func(e TenantExport) []string { return []string{timeKey(e.CreatedAt), e.ID.String()} })
	return out, next, nil
}

func (s *Store) GetExport(ctx context.Context, sc Scope, tenantID, id uuid.UUID) (TenantExport, error) {
	var out TenantExport
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) (err error) {
		out, err = scanExport(tx.QueryRow(ctx, `SELECT `+exportCols+` FROM tenant_export WHERE tenant_id = $1 AND id = $2`,
			tenantID, id))
		return err
	})
	return out, err
}

// ExportBundle returns a ready export's bundle and records the download in the tenant's audit log.
func (s *Store) ExportBundle(ctx context.Context, sc Scope, tenantID, id uuid.UUID) (TenantExport, []byte, error) {
	var out TenantExport
	var bundle []byte
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var err error
		out, err = scanExport(tx.QueryRow(ctx, `SELECT `+exportCols+` FROM tenant_export WHERE tenant_id = $1 AND id = $2`,
			tenantID, id))
		if err != nil {
			return err
		}
		switch {
		case out.State == "expired" || out.State == "ready" && out.ExpiresAt != nil && !out.ExpiresAt.After(time.Now()):
			return ErrExportExpired
		case out.State != "ready":
			return fmt.Errorf("%w: the export is %s, not ready", ErrConflict, out.State)
		}
		if err := tx.QueryRow(ctx, `SELECT bundle FROM tenant_export WHERE id = $1`, id).Scan(&bundle); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "tenant_export.downloaded", exportTarget(out),
			map[string]any{"id": out.ID, "sha256": out.SHA256, "size_bytes": out.SizeBytes})
	})
	if err == nil {
		bundle, err = s.openBundle(ctx, tenantID, id, bundle)
	}
	return out, bundle, err
}

func exportAAD(id uuid.UUID) string { return "tenant_export:" + id.String() }

// sealBundle seals a bundle under the tenant's key when tenant keys are on (technical specification §9.2), so a
// bundle at rest is shredded with the tenant's keys.
func (s *Store) sealBundle(ctx context.Context, tid, id uuid.UUID, bundle []byte) ([]byte, error) {
	if !s.tenantKeys.Sealing() {
		return bundle, nil
	}
	return s.tenantKeys.Seal(ctx, tid, bundle, exportAAD(id))
}

// openBundle opens a sealed bundle; bundles stored before tenant keys were turned on are plain zip files.
func (s *Store) openBundle(ctx context.Context, tid, id uuid.UUID, bundle []byte) ([]byte, error) {
	if owner, _, sealed := TenantOf(bundle); !sealed || owner != tid {
		return bundle, nil
	}
	if s.tenantKeys == nil {
		return nil, errors.New("the export is sealed under the tenant's key and tenant keys are not configured")
	}
	return s.tenantKeys.open(ctx, bundle, exportAAD(id), true)
}

// ClaimExport takes the oldest queued export (or one whose worker died while running it) for the privacy worker,
// and counts the attempt; the worker gives up on one over MaxExportAttempts.
func (s *Store) ClaimExport(ctx context.Context) (TenantExport, error) {
	var out TenantExport
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) (err error) {
		out, err = scanExport(tx.QueryRow(ctx, `UPDATE tenant_export SET state = 'running', started_at = now(),
				attempts = attempts + 1
			WHERE id = (SELECT id FROM tenant_export
				WHERE state = 'queued' OR state = 'running' AND started_at < now() - interval '15 minutes'
				ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED)
			RETURNING `+exportCols))
		return err
	})
	return out, err
}

// FinishExport stores the bundle and makes it downloadable for ExportTTL. A bundle over MaxExportBytes fails the
// export instead.
func (s *Store) FinishExport(ctx context.Context, e TenantExport, bundle []byte) (TenantExport, error) {
	if len(bundle) > MaxExportBytes {
		return s.FailExport(ctx, e, exportTooLarge().Error())
	}
	sum := sha256.Sum256(bundle)
	stored, err := s.sealBundle(ctx, e.TenantID, e.ID, bundle)
	if err != nil {
		return TenantExport{}, err
	}
	var out TenantExport
	err = s.tx(ctx, Scope{TenantID: e.TenantID}, func(tx pgx.Tx) (err error) {
		out, err = scanExport(tx.QueryRow(ctx, `UPDATE tenant_export SET state = 'ready', bundle = $3,
			size_bytes = $4, sha256 = $5, finished_at = now(), expires_at = now() + $6::interval, error = NULL
			WHERE tenant_id = $1 AND id = $2 RETURNING `+exportCols,
			e.TenantID, e.ID, stored, len(bundle), sum[:], fmt.Sprintf("%d seconds", int(ExportTTL.Seconds()))))
		if err != nil {
			return err
		}
		return audit(ctx, tx, e.TenantID, "tenant_export.completed", exportTarget(out), out)
	})
	return out, err
}

func (s *Store) FailExport(ctx context.Context, e TenantExport, reason string) (TenantExport, error) {
	var out TenantExport
	err := s.tx(ctx, Scope{TenantID: e.TenantID}, func(tx pgx.Tx) (err error) {
		out, err = scanExport(tx.QueryRow(ctx, `UPDATE tenant_export SET state = 'failed', error = $3,
			finished_at = now() WHERE tenant_id = $1 AND id = $2 RETURNING `+exportCols, e.TenantID, e.ID, reason))
		if err != nil {
			return err
		}
		return audit(ctx, tx, e.TenantID, "tenant_export.failed", exportTarget(out), out)
	})
	return out, err
}

// ExpireExports clears bundles past their expiry.
func (s *Store) ExpireExports(ctx context.Context) (int64, error) {
	var n int64
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE tenant_export SET state = 'expired', bundle = NULL
			WHERE state = 'ready' AND expires_at <= now()`)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// TenantBundle is what a tenant export holds (technical specification §14.1). Secrets (placement passwords,
// invitation tokens, sign-up codes, the identity provider's client secret, SCIM and agent credentials, streaming
// destinations' signing secrets) are never included; erased users appear under their pseudonym. Sections were added
// to v1 over time, so a reader ignores the fields it does not know.
type TenantBundle struct {
	Format         string          `json:"format"`
	ExportID       uuid.UUID       `json:"export_id"`
	GeneratedAt    time.Time       `json:"generated_at"`
	Tenant         Tenant          `json:"tenant"`
	Workspaces     []Workspace     `json:"workspaces"`
	Members        []MemberListing `json:"members"` // as the member list shows them
	Invitations    []Invitation    `json:"invitations"`
	Grants         []Grant         `json:"grants"`
	Roles          []Role          `json:"roles"` // the app roles the grants use
	Placements     []Placement     `json:"placements"`
	Bindings       []Binding       `json:"bindings,omitempty"` // of services other than "main", which placements are
	SecurityPolicy SecurityPolicy  `json:"security_policy"`
	Retention      Retention       `json:"retention"`
	// RoleCollections are the tenant's role collections with their roles (collections.go)
	RoleCollections []RoleCollection `json:"role_collections"`
	// RoleCollectionAssignments are who they are given to: members and directory groups
	RoleCollectionAssignments []RoleCollectionAssignment `json:"role_collection_assignments"`
	// Portal is its portal's settings, when it changed any (portal.go), without the client's internal id
	Portal      *TenantPortal  `json:"portal,omitempty"`
	SignupLinks []SignupLink   `json:"signup_links"` // without their codes
	Domains     []BundleDomain `json:"domains"`
	SSO         *BundleSSO     `json:"sso,omitempty"` // the connection, when there is one
	// SCIMConnections are the live SCIM tokens' records; SCIMUsers and SCIMGroups are SCIM resources as the SCIM
	// API returns them, without the addresses it adds (meta.location, $ref)
	SCIMConnections   []SCIMToken        `json:"scim_connections"`
	SCIMUsers         []map[string]any   `json:"scim_users"`
	SCIMGroups        []map[string]any   `json:"scim_groups"`
	SCIMGroupMappings []SCIMGroupMapping `json:"scim_group_mappings"`
	Agents            []Agent            `json:"agents"`
	AgentConsents     []Consent          `json:"agent_consents"` // withdrawn and expired ones too
	AccessReviews     []AccessReview     `json:"access_reviews"` // with their items and decisions
	OversightRecords  []BundleOversight  `json:"oversight_records"`
	Entitlements      Entitlements       `json:"entitlements"` // plan, overrides, effective limits and use now
	UsageCounters     []BundleUsage      `json:"usage_counters"`
	Billing           *BillingCustomer   `json:"billing,omitempty"` // the link to the billing system, when there is one
	SupportAccess     []SupportAccess    `json:"support_access"`
	AuditSinks        []AuditSink        `json:"audit_sinks"`
	Audit             BundleAudit        `json:"audit"` // last: it is written page by page
}

// BundleDomain is a domain the tenant claimed.
type BundleDomain struct {
	Domain
	Verified bool `json:"verified"`
}

// BundleSSO is the tenant's single sign-on connection.
type BundleSSO struct {
	SSOConnection
	HasClientSecret bool `json:"has_client_secret"` // the secret itself is never exported
}

// BundleOversight is what Matura keeps of an oversight record beside its audit event, which has the rest.
type BundleOversight struct {
	App        string    `json:"app"`
	ID         string    `json:"id"` // the app's id for it
	Kind       string    `json:"kind"`
	AgentID    uuid.UUID `json:"agent_id"`
	PersonID   uuid.UUID `json:"person_id"`
	Action     string    `json:"action"`
	OccurredAt time.Time `json:"occurred_at"`
	RecordedAt time.Time `json:"recorded_at"`
}

// BundleUsage is the running total of one meter over one period.
type BundleUsage struct {
	Meter       string    `json:"meter"`
	Period      string    `json:"period"` // month, day or total
	PeriodStart time.Time `json:"period_start"`
	Quantity    int64     `json:"quantity"`
}

// BundleAudit is the tenant's audit chain from its anchor to its head, with hashes, so the receiver can check it.
type BundleAudit struct {
	AnchorSeq  int64        `json:"anchor_seq"`
	AnchorHash string       `json:"anchor_hash"`
	HeadSeq    int64        `json:"head_seq"`
	HeadHash   string       `json:"head_hash"`
	Events     []AuditEvent `json:"events"`
}

// BuildTenantBundle reads the tenant's data for export (the technical specification §14.1 lists what is in it and
// what is not) in one repeatable-read snapshot. The audit chain, which can be far larger than the rest, is encoded
// page by page; every other record is counted as it is read; and reading stops with ErrExportTooLarge once the bundle
// passes MaxExportBytes, so memory is bounded by the cap.
func (s *Store) BuildTenantBundle(ctx context.Context, tenantID, exportID uuid.UUID) ([]byte, error) {
	b := TenantBundle{Format: ExportFormat, ExportID: exportID, GeneratedAt: time.Now().UTC()}
	var out bytes.Buffer
	// the bundle ends with the audit events: the last field of the last field
	const closing = `]}}`
	ctx = LongWork(ctx)
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error {
			if err := s.setScope(ctx, tx, Scope{TenantID: tenantID}); err != nil {
				return err
			}
			red, err := loadRedactor(ctx, tx)
			if err != nil {
				return err
			}
			if b.Tenant, err = scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE id = $1`, tenantID)); err != nil {
				return err
			}
			if err := readSections(ctx, tx, tenantID, red, &b); err != nil {
				return err
			}
			var head, anchor []byte
			err = tx.QueryRow(ctx, `SELECT seq, hash, anchor_seq, anchor_hash FROM audit_chain WHERE chain = $1`, tenantID).
				Scan(&b.Audit.HeadSeq, &head, &b.Audit.AnchorSeq, &anchor)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if len(anchor) == 0 {
				anchor = genesis
			}
			if len(head) == 0 {
				head = genesis
			}
			b.Audit.HeadHash, b.Audit.AnchorHash = hex.EncodeToString(head), hex.EncodeToString(anchor)
			b.Audit.Events = []AuditEvent{}
			empty, err := json.Marshal(b)
			if err != nil {
				return err
			}
			opened, ok := bytes.CutSuffix(empty, []byte(closing))
			if !ok {
				return errors.New("the tenant bundle must end with its audit events")
			}
			out.Write(opened)
			for after, first := b.Audit.AnchorSeq, true; ; {
				if out.Len()+len(closing) > MaxExportBytes {
					return exportTooLarge()
				}
				page, err := chainPage(ctx, tx, tenantID, after, 1000, nil, nil)
				if err != nil {
					return err
				}
				for i := range page {
					red.event(&page[i])
					after = page[i].Seq
					event, err := json.Marshal(page[i])
					if err != nil {
						return err
					}
					if !first {
						out.WriteByte(',')
					}
					first = false
					out.Write(event)
					if out.Len()+len(closing) > MaxExportBytes {
						return exportTooLarge()
					}
				}
				if len(page) < 1000 {
					out.WriteString(closing)
					return nil
				}
			}
		})
	if err != nil {
		return nil, mapErr(err)
	}
	return out.Bytes(), nil
}

// exportBudget is what is left of MaxExportBytes while a bundle's records are read.
type exportBudget int

// count takes the encoded size of v from the budget and refuses once it is spent.
func (left *exportBudget) count(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if *left -= exportBudget(len(b)); *left < 0 {
		return exportTooLarge()
	}
	return nil
}

// section reads one list of the bundle, counting each record as it arrives. The list is never nil: a section without
// records is [] in the bundle.
func section[T any](ctx context.Context, tx pgx.Tx, left *exportBudget, scan func(pgx.CollectableRow) (T, error),
	q string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		if err := left.count(v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// read adapts a reader of one row to section.
func read[T any](scan func(pgx.Row) (T, error)) func(pgx.CollectableRow) (T, error) {
	return func(r pgx.CollectableRow) (T, error) { return scan(r) }
}

// readSections fills in everything of b but the tenant and the audit chain. tx is the export's snapshot, in the
// tenant's scope; each query names the tenant besides.
func readSections(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, red *redactor, b *TenantBundle) error {
	left := exportBudget(MaxExportBytes)
	var err error
	if b.Workspaces, err = section(ctx, tx, &left, read(scanWorkspace), `SELECT `+workspaceCols+` FROM workspace
		WHERE tenant_id = $1 AND status <> 'deleted' ORDER BY is_default DESC, name`, tenantID); err != nil {
		return err
	}
	if b.Members, err = section(ctx, tx, &left, read(scanMemberListing), `SELECT `+memberListingCols+`
		FROM membership m JOIN app_user u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.status <> 'removed' ORDER BY lower(u.email)`, tenantID); err != nil {
		return err
	}
	if b.Invitations, err = section(ctx, tx, &left, read(scanInvitation), `SELECT `+invitationCols+`
		FROM invitation WHERE tenant_id = $1 ORDER BY created_at DESC`, tenantID); err != nil {
		return err
	}
	if b.Grants, err = section(ctx, tx, &left, read(scanGrant), `SELECT `+grantCols+`
		FROM role_grant g JOIN app a ON a.id = g.app_id
		WHERE g.tenant_id = $1 AND g.status = 'active' ORDER BY a.slug, g.role, g.id`, tenantID); err != nil {
		return err
	}
	if b.Roles, err = section(ctx, tx, &left, read(scanRole), `SELECT `+roleCols+`
		FROM app_role r JOIN app a ON a.id = r.app_id
		WHERE (r.app_id, r.name) IN (SELECT app_id, role FROM role_grant WHERE tenant_id = $1 AND status = 'active')
		ORDER BY a.slug, r.name`, tenantID); err != nil {
		return err
	}
	if b.Placements, err = section(ctx, tx, &left, func(r pgx.CollectableRow) (Placement, error) {
		p, err := scanPlacement(r)
		p.HideInstallation() // the export is the tenant's
		return p, err
	}, `SELECT `+placementCols+` FROM binding WHERE tenant_id = $1 AND service = 'main' ORDER BY created_at`,
		tenantID); err != nil {
		return err
	}
	if b.Bindings, err = section(ctx, tx, &left, func(r pgx.CollectableRow) (Binding, error) {
		x, err := scanBinding(r)
		x.HideInstallation()
		return x, err
	}, `SELECT `+bindingCols+` FROM binding WHERE tenant_id = $1 AND service <> 'main' ORDER BY created_at, service`,
		tenantID); err != nil {
		return err
	}
	if b.SecurityPolicy, err = getPolicy(ctx, tx, tenantID); err != nil {
		return err
	}
	if b.Retention, err = getRetention(ctx, tx, tenantID); err != nil {
		return err
	}
	if err := readAccessSections(ctx, tx, tenantID, &left, b); err != nil {
		return err
	}
	if err := readDirectorySections(ctx, tx, tenantID, red, &left, b); err != nil {
		return err
	}
	return readAccountSections(ctx, tx, tenantID, &left, b)
}

// readAccessSections reads who may get access and how it was checked: role collections, the portal, sign-up links,
// agents and the consents given to them, access reviews and the oversight of agents.
func readAccessSections(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, left *exportBudget, b *TenantBundle) error {
	collections, err := exportRoleCollections(ctx, tx, tenantID)
	if err != nil {
		return err
	}
	if b.RoleCollections = nonNilSlice(collections); len(collections) > 0 {
		if err := left.count(collections); err != nil {
			return err
		}
	}
	// the assignments as they were made; who holds a collection through a group follows from scim_groups
	if b.RoleCollectionAssignments, err = section(ctx, tx, left, func(r pgx.CollectableRow) (RoleCollectionAssignment, error) {
		var a RoleCollectionAssignment
		err := r.Scan(&a.ID, &a.CollectionID, &a.Subject, &a.UserID, &a.Email, &a.DisplayName, &a.Group, &a.Source,
			&a.CreatedBy, &a.CreatedAt)
		return a, err
	}, `SELECT a.id, a.collection_id, a.subject, a.user_id, u.email, u.display_name, coalesce(a.group_name, ''),
			a.source, a.created_by, a.created_at
		FROM role_collection_assignment a LEFT JOIN app_user u ON u.id = a.user_id
		WHERE a.tenant_id = $1 ORDER BY a.collection_id, a.created_at, a.id`, tenantID); err != nil {
		return err
	}
	if b.Portal, err = exportTenantPortal(ctx, tx, tenantID); err != nil {
		return err
	}
	if b.SignupLinks, err = section(ctx, tx, left, read(scanSignupLink), `SELECT `+signupLinkCols+signupLinkFrom+`
		WHERE l.tenant_id = $1 ORDER BY l.created_at DESC, l.id`, tenantID); err != nil {
		return err
	}
	// an agent's grants are among the grants read above
	granted := map[uuid.UUID][]Grant{}
	for _, g := range b.Grants {
		if g.SubjectType == "user" {
			granted[g.SubjectID] = append(granted[g.SubjectID], g)
		}
	}
	if b.Agents, err = section(ctx, tx, left, func(r pgx.CollectableRow) (Agent, error) {
		a, err := scanAgent(r)
		if g := granted[a.ID]; g != nil {
			a.Grants = g
		}
		return a, err
	}, `SELECT `+agentCols+` FROM agent WHERE tenant_id = $1 AND status <> 'deleted' ORDER BY lower(name), id`,
		tenantID); err != nil {
		return err
	}
	if b.AgentConsents, err = section(ctx, tx, left, read(scanConsent), `SELECT `+consentCols+consentFrom+`
		WHERE c.tenant_id = $1 ORDER BY c.granted_at DESC, c.id`, tenantID); err != nil {
		return err
	}
	if b.AccessReviews, err = section(ctx, tx, left, read(scanReview), `SELECT `+reviewCols+`
		FROM access_review r WHERE r.tenant_id = $1 ORDER BY r.created_at DESC, r.id DESC`, tenantID); err != nil {
		return err
	}
	for i := range b.AccessReviews {
		items, err := reviewItems(ctx, tx, b.AccessReviews[i].ID)
		if err != nil {
			return err
		}
		if err := left.count(items); err != nil {
			return err
		}
		b.AccessReviews[i].Items = items
	}
	b.OversightRecords, err = section(ctx, tx, left, func(r pgx.CollectableRow) (BundleOversight, error) {
		var o BundleOversight
		err := r.Scan(&o.App, &o.ID, &o.Kind, &o.AgentID, &o.PersonID, &o.Action, &o.OccurredAt, &o.RecordedAt)
		return o, err
	}, `SELECT a.slug, o.event_id, o.kind, o.agent_id, o.person_id, o.action, o.occurred_at, o.recorded_at
		FROM agent_oversight o JOIN app a ON a.id = o.app_id
		WHERE o.tenant_id = $1 ORDER BY o.occurred_at, a.slug, o.event_id`, tenantID)
	return err
}

// readDirectorySections reads how people sign in and are provisioned: domains, single sign-on and SCIM.
func readDirectorySections(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, red *redactor, left *exportBudget,
	b *TenantBundle) error {
	var err error
	if b.Domains, err = section(ctx, tx, left, func(r pgx.CollectableRow) (BundleDomain, error) {
		d, err := scanDomain(r)
		return BundleDomain{Domain: d, Verified: d.VerifiedAt != nil}, err
	}, `SELECT `+domainCols+` FROM tenant_domain WHERE tenant_id = $1 ORDER BY domain`, tenantID); err != nil {
		return err
	}
	sso, err := scanSSO(tx.QueryRow(ctx, `SELECT `+ssoCols+` FROM tenant_sso WHERE tenant_id = $1`, tenantID))
	switch {
	case err == nil:
		b.SSO = &BundleSSO{SSOConnection: sso, HasClientSecret: len(sso.SealedSecret) > 0}
	case !errors.Is(err, ErrNotFound):
		return err
	}
	if b.SCIMConnections, err = section(ctx, tx, left, read(scanSCIMToken), `SELECT `+scimTokenCols+`
		FROM scim_token WHERE tenant_id = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())
		ORDER BY created_at, id`, tenantID); err != nil {
		return err
	}

	// erasure deletes an erased person's provisioned records (DeleteUser); one that names them all the same is exported
	// with the pseudonym only
	erasedIDs, err := section(ctx, tx, left, func(r pgx.CollectableRow) (uuid.UUID, error) {
		var id uuid.UUID
		return id, r.Scan(&id)
	}, `SELECT u.user_id FROM scim_user u JOIN app_user a ON a.id = u.user_id
		WHERE u.tenant_id = $1 AND a.status = 'deleted'`, tenantID)
	if err != nil {
		return err
	}
	gone := map[uuid.UUID]bool{}
	for _, id := range erasedIDs {
		gone[id] = true
	}
	users, err := section(ctx, tx, left, read(scanSCIMUser), `SELECT `+scimUserCols+`
		FROM scim_user u WHERE u.tenant_id = $1 ORDER BY u.created_at, u.user_id`, tenantID)
	if err != nil {
		return err
	}
	if err := scimGroupsOf(ctx, tx, tenantID, users); err != nil {
		return err
	}
	b.SCIMUsers = make([]map[string]any, len(users))
	for i, u := range users {
		if gone[u.UserID] {
			p := Pseudonym(u.UserID)
			u = SCIMUser{UserID: u.UserID, UserName: p, DisplayName: &p, Active: u.Active, Version: u.Version,
				CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt, Groups: u.Groups}
		}
		b.SCIMUsers[i] = exportSCIMUser(u)
		if err := left.count(b.SCIMUsers[i]["groups"]); err != nil {
			return err
		}
	}

	groups, err := section(ctx, tx, left, read(scanSCIMGroup), `SELECT `+scimGroupCols+`
		FROM scim_group g WHERE g.tenant_id = $1 ORDER BY g.created_at, g.id`, tenantID)
	if err != nil {
		return err
	}
	if err := scimMembersOf(ctx, tx, tenantID, groups); err != nil {
		return err
	}
	b.SCIMGroups = make([]map[string]any, len(groups))
	for i, g := range groups {
		for j, m := range g.Members {
			if gone[m.ID] {
				g.Members[j].Display = Pseudonym(m.ID)
			}
		}
		b.SCIMGroups[i] = exportSCIMGroup(g)
		if err := left.count(b.SCIMGroups[i]["members"]); err != nil {
			return err
		}
	}

	// the mappings to app roles and, as the API lists them too, the collections given to directory groups
	b.SCIMGroupMappings, err = section(ctx, tx, left, func(r pgx.CollectableRow) (SCIMGroupMapping, error) {
		var m SCIMGroupMapping
		err := r.Scan(&m.ID, &m.TenantID, &m.Group, &m.App, &m.Role, &m.Version, &m.CreatedAt, &m.CollectionID,
			&m.Collection)
		return m, err
	}, `SELECT * FROM (
			SELECT `+scimMappingCols+`, NULL::uuid AS collection_id, '' AS collection
			FROM scim_group_mapping mp JOIN app a ON a.id = mp.app_id WHERE mp.tenant_id = $1
			UNION ALL
			SELECT x.id, x.tenant_id, x.group_name, '', '', 0, x.created_at, c.id, c.name
			FROM role_collection_assignment x
			JOIN role_collection c ON c.tenant_id = x.tenant_id AND c.id = x.collection_id
			WHERE x.tenant_id = $1 AND x.subject = 'group') m
		ORDER BY lower(group_name), collection_id IS NOT NULL, slug, role, collection, id`, tenantID)
	return err
}

// readAccountSections reads what the installation keeps about the tenant as its customer: plan and use, the billing
// link, operators' support access and where the audit log is streamed to.
func readAccountSections(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, left *exportBudget, b *TenantBundle) error {
	var err error
	if b.Entitlements, err = entitlementsOf(ctx, tx, tenantID); err != nil {
		return err
	}
	if b.UsageCounters, err = section(ctx, tx, left, func(r pgx.CollectableRow) (BundleUsage, error) {
		var u BundleUsage
		err := r.Scan(&u.Meter, &u.Period, &u.PeriodStart, &u.Quantity)
		return u, err
	}, `SELECT meter, period, period_start, quantity FROM usage_counter WHERE tenant_id = $1
		ORDER BY meter, period, period_start`, tenantID); err != nil {
		return err
	}
	billing, err := section(ctx, tx, left, func(r pgx.CollectableRow) (BillingCustomer, error) {
		var c BillingCustomer
		err := r.Scan(&c.TenantID, &c.Provider, &c.CustomerID, &c.SubscriptionID, &c.Version, &c.UpdatedAt)
		return c, err
	}, `SELECT tenant_id, provider, customer_id, subscription_id, version, updated_at FROM billing_customer
		WHERE tenant_id = $1`, tenantID)
	if err != nil {
		return err
	}
	if len(billing) > 0 {
		b.Billing = &billing[0]
	}
	if b.SupportAccess, err = section(ctx, tx, left, read(scanSupport), `SELECT `+supportCols+supportFrom+`
		WHERE s.tenant_id = $1 ORDER BY s.requested_at DESC, s.id`, tenantID); err != nil {
		return err
	}
	b.AuditSinks, err = section(ctx, tx, left, read(scanAuditSink), `SELECT `+auditSinkCols+`
		FROM audit_sink WHERE tenant_id = $1 ORDER BY created_at, id`, tenantID)
	return err
}

// exportSCIMUser is the SCIM resource of a provisioned user as GET …/Users returns it, without meta.location and the
// groups' $ref, which are addresses of this installation.
func exportSCIMUser(u SCIMUser) map[string]any {
	res := map[string]any{}
	maps.Copy(res, u.Extra)
	schemas := []string{"urn:ietf:params:scim:schemas:core:2.0:User"}
	if len(u.Enterprise) > 0 {
		const enterprise = "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
		schemas = append(schemas, enterprise)
		res[enterprise] = u.Enterprise
	}
	res["schemas"], res["id"], res["userName"], res["active"] = schemas, u.UserID.String(), u.UserName, u.Active
	if u.ExternalID != nil {
		res["externalId"] = *u.ExternalID
	}
	if u.DisplayName != nil {
		res["displayName"] = *u.DisplayName
	}
	switch {
	case len(u.Emails) > 0:
		res["emails"] = u.Emails
	case u.Email != "":
		res["emails"] = []map[string]any{{"value": u.Email, "type": "work", "primary": true}}
	}
	groups := make([]map[string]any, 0, len(u.Groups))
	for _, g := range u.Groups {
		groups = append(groups, map[string]any{"value": g.ID.String(), "display": g.Display, "type": "direct"})
	}
	res["groups"] = groups
	res["meta"] = exportSCIMMeta("User", u.Version, u.CreatedAt, u.UpdatedAt)
	return res
}

// exportSCIMGroup is the SCIM resource of a group with its members, as exportSCIMUser is of a user.
func exportSCIMGroup(g SCIMGroup) map[string]any {
	members := make([]map[string]any, 0, len(g.Members))
	for _, m := range g.Members {
		members = append(members, map[string]any{"value": m.ID.String(), "display": m.Display, "type": "User"})
	}
	res := map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:Group"}, "id": g.ID.String(),
		"displayName": g.DisplayName, "members": members,
		"meta": exportSCIMMeta("Group", g.Version, g.CreatedAt, g.UpdatedAt)}
	if g.ExternalID != nil {
		res["externalId"] = *g.ExternalID
	}
	return res
}

func exportSCIMMeta(kind string, version int64, created, updated time.Time) map[string]any {
	return map[string]any{"resourceType": kind, "created": created.UTC().Format(time.RFC3339),
		"lastModified": updated.UTC().Format(time.RFC3339), "version": `W/"` + strconv.FormatInt(version, 10) + `"`}
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
