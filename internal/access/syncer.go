// SPDX-License-Identifier: Apache-2.0

package access

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/fga"
	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/store"
)

const syncLock = 7351009

// Syncer mirrors Matura's facts into OpenFGA: tenant roles from memberships, workspaces' tenants, and app role
// grants. It reads the outbox from its own cursor and applies each change before moving the cursor, so a crash
// repeats changes (writes ignore duplicates and missing tuples) and loses none. A change that can never be applied,
// because OpenFGA refuses what it says or maturad cannot read it, is skipped after SkipAfter attempts in a row,
// counted and audited; one that fails for any other reason is tried until it succeeds. Every maturad replica runs one;
// an advisory lock makes exactly one of them active.
type Syncer struct {
	Service  *Service
	Interval time.Duration // between rounds; default 1 s
	Batch    int           // outbox rows per round; default 500
	// SkipAfter is how many attempts in a row a change that is refused or unreadable gets before it is skipped;
	// default 20.
	SkipAfter int

	// refused counts the attempts at the change refusedSeq that failed for good. Only the loop's goroutine uses them.
	refusedSeq int64
	refused    int
}

// payloadError is a change whose payload cannot be read.
type payloadError struct{ err error }

func (e *payloadError) Error() string { return "unreadable change payload: " + e.err.Error() }
func (e *payloadError) Unwrap() error { return e.err }

func decode(payload []byte, out any) error {
	if err := json.Unmarshal(payload, out); err != nil {
		return &payloadError{err}
	}
	return nil
}

// permanent says whether applying the same change again can only fail the same way.
func permanent(err error) bool {
	var fe *fga.Error
	var pe *payloadError
	return errors.As(err, &pe) || (errors.As(err, &fe) && fe.Invalid())
}

// Run loops until ctx ends, taking over when the active replica goes away.
func (s *Syncer) Run(ctx context.Context) {
	stats.Standing(stats.PermissionSync)
	for ctx.Err() == nil {
		lctx, release, ok, err := s.Service.Store.TryLeader(ctx, syncLock)
		if err != nil && ctx.Err() == nil {
			s.Service.log().Warn("permissions sync: leader check failed", "err", err)
		}
		if ok {
			done := stats.Leading(stats.PermissionSync)
			s.lead(lctx)
			done()
			release()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *Syncer) lead(ctx context.Context) {
	interval := s.Interval
	if interval == 0 {
		interval = time.Second
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		err := s.Round(ctx)
		if ctx.Err() == nil {
			stats.Round(stats.PermissionSync, err)
			if err != nil {
				s.Service.log().Warn("permissions sync round failed", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Round applies the outbox changes after the cursor, or writes every current fact when there is no cursor (first
// run, a new store, or a cursor older than the outbox keeps). Tests call it directly.
func (s *Syncer) Round(ctx context.Context) error {
	if _, _, err := s.Service.Ready(ctx); err != nil {
		return s.Service.Checked(ctx, err)
	}
	st, err := s.Service.Store.FGAState(ctx)
	if err != nil {
		return err
	}
	if st.Cursor == nil {
		return s.resync(ctx)
	}
	batch := s.Batch
	if batch == 0 {
		batch = 500
	}
	changes, err := s.Service.Store.OutboxAfter(ctx, *st.Cursor, batch)
	if errors.Is(err, store.ErrGone) {
		return s.resync(ctx)
	}
	if err != nil {
		return err
	}
	cursor := *st.Cursor
	defer func() {
		if cursor != *st.Cursor {
			if err := s.Service.Store.AdvanceFGACursor(context.WithoutCancel(ctx), cursor); err != nil {
				s.Service.log().Warn("permissions sync: saving cursor failed", "err", err)
			}
		}
	}()
	for _, c := range changes {
		if err := s.apply(ctx, c); err != nil {
			if !s.giveUp(c, err) {
				return s.Service.Checked(ctx, err)
			}
			if serr := s.Service.Store.SkipFGAChange(ctx, c, err); serr != nil {
				return serr
			}
			s.Service.log().Error("permissions sync: a change cannot be applied and is skipped; OpenFGA may now differ "+
				"from Matura's records", "change", c.ID, "seq", c.Seq, "type", c.Type, "subject", c.Subject, "err", err)
		}
		s.refused = 0
		cursor = c.Seq
	}
	return nil
}

// giveUp counts a failed attempt at a change and says whether it was the last it gets.
func (s *Syncer) giveUp(c store.Change, err error) bool {
	if !permanent(err) {
		s.refused = 0
		return false
	}
	if s.refusedSeq != c.Seq {
		s.refusedSeq, s.refused = c.Seq, 0
	}
	s.refused++
	limit := s.SkipAfter
	if limit <= 0 {
		limit = 20
	}
	return s.refused >= limit
}

// resync writes every current fact, deletes the tuples of facts that have ended, then continues from the outbox
// position the facts were read at: changes made since are applied again.
func (s *Syncer) resync(ctx context.Context) error {
	storeID, base, err := s.Service.Ready(ctx)
	if err != nil {
		return err
	}
	facts, err := s.Service.Store.FGAFacts(ctx)
	if err != nil {
		return err
	}
	var writes []fga.TupleKey
	for _, m := range facts.Members {
		writes = append(writes, memberTuple(m))
	}
	for _, w := range facts.Workspaces {
		writes = append(writes, workspaceTuple(w))
	}
	for _, g := range facts.Grants {
		writes = append(writes, grantTuple(g, g.Role))
	}
	for _, g := range facts.Groups {
		writes = append(writes, groupTuple(g))
	}
	current := make(map[fga.TupleKey]bool, len(writes))
	for _, k := range writes {
		current[k] = true
	}
	for len(writes) > 0 {
		n := min(len(writes), fga.MaxWrite)
		if err := s.Service.Client.Write(ctx, storeID, base, writes[:n], nil); err != nil {
			return s.Service.Checked(ctx, err)
		}
		writes = writes[n:]
	}
	removed, err := s.deleteWhere(ctx, storeID, base, func(k fga.TupleKey) bool { return maturas(k) && !current[k] })
	if err != nil {
		return s.Service.Checked(ctx, err)
	}
	apps, err := s.Service.Store.ListApps(ctx)
	if err != nil {
		return err
	}
	for _, a := range apps {
		s.writeModel(ctx, a)
	}
	s.Service.log().Info("permissions synced in full", "members", len(facts.Members),
		"workspaces", len(facts.Workspaces), "grants", len(facts.Grants), "stale_removed", removed)
	return s.Service.Store.SetFGACursor(ctx, &facts.Cursor)
}

// maturas says whether a tuple is one the sync keeps from Matura's own records: apps cannot write these, and every
// tuple on an app's own types is the app's.
func maturas(k fga.TupleKey) bool {
	typ, _, _ := strings.Cut(k.Object, ":")
	switch typ {
	case "tenant":
		return slices.Contains(fga.TenantRoles, k.Relation)
	case "workspace":
		return k.Relation == "tenant"
	case "group":
		return k.Relation == "member"
	case "role":
		return k.Relation == "assignee"
	}
	return false
}

// deleteWhere deletes the store's tuples that match and says how many. OpenFGA cannot read by type or id prefix alone,
// so this reads the whole store once, and deletes after reading so that the pages do not shift meanwhile.
func (s *Syncer) deleteWhere(ctx context.Context, storeID, base string, match func(fga.TupleKey) bool) (int, error) {
	var matched []fga.TupleKey
	token := ""
	for {
		page, next, err := s.Service.Client.Read(ctx, storeID, nil, token)
		if err != nil {
			return 0, err
		}
		for _, k := range page {
			if match(k) {
				matched = append(matched, k)
			}
		}
		if next == "" {
			break
		}
		token = next
	}
	for rest := matched; len(rest) > 0; {
		n := min(len(rest), fga.MaxWrite)
		// deletes are not checked against a model's types, so the base model serves for apps' tuples too
		if err := s.Service.Client.Write(ctx, storeID, base, nil, rest[:n]); err != nil {
			return 0, err
		}
		rest = rest[n:]
	}
	return len(matched), nil
}

func (s *Syncer) writeModel(ctx context.Context, a store.App) {
	_, _, _, err := s.Service.AppModel(ctx, a)
	var fe *fga.Error
	switch {
	case err == nil, errors.Is(err, ErrNoModel):
	case errors.As(err, &fe) && fe.Invalid():
		// OpenFGA refused the model: the app's checks answer with this error until its manifest is fixed
		s.Service.log().Warn("OpenFGA refused the app's authorization model", "app", a.Slug, "err", err)
	default:
		s.Service.log().Warn("writing the app's authorization model failed", "app", a.Slug, "err", err)
	}
}

func memberTuple(m store.Membership) fga.TupleKey {
	return fga.TupleKey{User: fga.UserSubject(m.TenantID, m.UserID), Relation: m.TenantRole,
		Object: fga.TenantObject(m.TenantID)}
}

func workspaceTuple(w store.Workspace) fga.TupleKey {
	return fga.TupleKey{User: fga.TenantObject(w.TenantID), Relation: "tenant", Object: fga.WorkspaceObject(w.TenantID, w.ID)}
}

func groupTuple(g store.SCIMGroupMember) fga.TupleKey {
	return fga.TupleKey{User: fga.UserSubject(g.TenantID, g.UserID), Relation: "member",
		Object: fga.GroupObject(g.TenantID, g.GroupID)}
}

func grantTuple(g store.Grant, role string) fga.TupleKey {
	user := fga.UserSubject(g.TenantID, g.SubjectID)
	if g.SubjectType == "group" {
		user = fga.GroupMembers(g.TenantID, g.SubjectID)
	}
	return fga.TupleKey{User: user, Relation: "assignee", Object: fga.RoleObject(g.TenantID, g.AppSlug, role, g.WorkspaceID)}
}

// apply turns one outbox change into tuple writes and deletes.
func (s *Syncer) apply(ctx context.Context, c store.Change) error {
	storeID, base, err := s.Service.Ready(ctx)
	if err != nil {
		return err
	}
	var writes, deletes []fga.TupleKey
	switch {
	case strings.HasPrefix(c.Type, "matura.membership."):
		var m store.Membership
		if err := decode(c.Payload, &m); err != nil {
			return err
		}
		for _, r := range fga.TenantRoles {
			k := memberTuple(m)
			k.Relation = r
			if m.Status == "active" && r == m.TenantRole {
				writes = append(writes, k)
			} else {
				deletes = append(deletes, k)
			}
		}
	case strings.HasPrefix(c.Type, "matura.workspace."):
		var w store.Workspace
		if err := decode(c.Payload, &w); err != nil {
			return err
		}
		if w.Status == "deleted" {
			deletes = append(deletes, workspaceTuple(w))
		} else {
			writes = append(writes, workspaceTuple(w))
		}
	case c.Type == "matura.grant.added" || c.Type == "matura.grant.revoked":
		var g store.Grant
		if err := decode(c.Payload, &g); err != nil {
			return err
		}
		if g.Status == "active" {
			writes = append(writes, grantTuple(g, g.Role))
		} else {
			deletes = append(deletes, grantTuple(g, g.Role))
		}
	case c.Type == "matura.grant.updated": // the role was renamed
		var g store.RenamedGrant
		if err := decode(c.Payload, &g); err != nil {
			return err
		}
		// The rename's own change (renameRole) knows only the current names, so after a second rename it no longer
		// finds this grant: take the tuple under the name it had away here. A later revocation of the grant removes
		// the tuple under the new name, which another grant may share, so a revoked grant deletes nothing else.
		if g.PreviousRole != "" {
			deletes = append(deletes, grantTuple(g.Grant, g.PreviousRole))
		}
		if g.Status == "active" {
			writes = append(writes, grantTuple(g.Grant, g.Role))
		}
	case c.Type == "matura.scim_group.member_added" || c.Type == "matura.scim_group.member_removed":
		var g store.SCIMGroupMember
		if err := decode(c.Payload, &g); err != nil {
			return err
		}
		if c.Type == "matura.scim_group.member_added" {
			writes = append(writes, groupTuple(g))
		} else {
			deletes = append(deletes, groupTuple(g))
		}
	case c.Type == "matura.app.role.updated":
		return s.renameRole(ctx, storeID, base, c)
	case c.Type == "matura.app.manifest.updated":
		var a store.App
		if err := decode(c.Payload, &a); err != nil {
			return err
		}
		s.writeModel(ctx, a)
		return nil
	case c.Type == "matura.tenant.deleting" && c.TenantID != nil:
		return s.purgeTenant(ctx, storeID, base, *c.TenantID)
	default:
		return nil
	}
	return s.Service.Client.Write(ctx, storeID, base, writes, deletes)
}

// renameRole moves grants' tuples to a role's new name (grants follow a rename in the database without events).
func (s *Syncer) renameRole(ctx context.Context, storeID, base string, c store.Change) error {
	var p struct {
		Previous string `json:"previous_name"`
		Role     struct {
			Name string `json:"name"`
		} `json:"role"`
	}
	if err := decode(c.Payload, &p); err != nil {
		return err
	}
	slug, _, _ := strings.Cut(strings.TrimPrefix(c.Subject, "apps/"), "/")
	if p.Previous == "" || p.Previous == p.Role.Name {
		return nil
	}
	app, err := s.Service.Store.GetApp(ctx, slug)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	grants, err := s.Service.Store.AppGrants(ctx, app.ID)
	if err != nil {
		return err
	}
	var writes, deletes []fga.TupleKey
	flush := func() error {
		err := s.Service.Client.Write(ctx, storeID, base, writes, deletes)
		writes, deletes = nil, nil
		return err
	}
	for _, g := range grants {
		if g.Role != p.Role.Name {
			continue
		}
		deletes = append(deletes, grantTuple(g, p.Previous))
		writes = append(writes, grantTuple(g, g.Role))
		if len(writes)+len(deletes) >= fga.MaxWrite {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

// purgeTenant deletes every tuple of a deleted tenant: its own facts and whatever its apps wrote.
func (s *Syncer) purgeTenant(ctx context.Context, storeID, base string, tid uuid.UUID) error {
	if _, err := s.deleteWhere(ctx, storeID, base,
		func(k fga.TupleKey) bool { return fga.InTenant(k.Object, tid) }); err != nil {
		return err
	}
	s.Service.log().Info("permissions of a deleted tenant removed", "tenant", tid)
	return nil
}
