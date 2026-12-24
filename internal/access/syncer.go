// SPDX-License-Identifier: Apache-2.0

package access

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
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
	Batch    int           // outbox rows per round, and records per page of a full sync; default 500
	// SkipAfter is how many attempts in a row a change that is refused or unreadable gets before it is skipped;
	// default 20.
	SkipAfter int
	// SweepEvery is the least time between two passes over the OpenFGA store for what apps wrote about deleted
	// organisations; default 1 h.
	SweepEvery time.Duration

	// refused counts the attempts at the change refusedSeq that failed for good. Only the loop's goroutine uses them.
	refusedSeq int64
	refused    int
	// sweep is the pass for deleted organisations in progress, a part of it in each round; purged is whether one was
	// deleted since it began, and due whether that made a pass due. Only the loop's goroutine uses them.
	sweep       *scan
	purged, due bool
}

func (s *Syncer) batch() int {
	if s.Batch <= 0 {
		return 500
	}
	return s.Batch
}

func (s *Syncer) sweepEvery() time.Duration {
	if s.SweepEvery <= 0 {
		return time.Hour
	}
	return s.SweepEvery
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
	s.sweep = nil // another replica may have led meanwhile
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
	batch := s.batch()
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
	if len(changes) < batch && (st.SweepDue || s.due) { // nothing waits
		return s.sweepDeleted(ctx)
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
// position taken before the first fact was read: changes made since are applied again. It holds one page of records and
// of tuples at a time.
func (s *Syncer) resync(ctx context.Context) error {
	storeID, base, err := s.Service.Ready(ctx)
	if err != nil {
		return err
	}
	cursor, err := s.Service.Store.FGAHead(ctx)
	if err != nil {
		return err
	}
	var members, workspaces, grants int
	var at store.FactPos
	for more := true; more; {
		var facts store.AccessFacts
		if facts, at, more, err = s.Service.Store.FGAFactsPage(ctx, uuid.Nil, at, s.batch()); err != nil {
			return err
		}
		if err := s.write(ctx, storeID, base, tuples(facts), nil); err != nil {
			return s.Service.Checked(ctx, err)
		}
		members, workspaces, grants = members+len(facts.Members), workspaces+len(facts.Workspaces), grants+len(facts.Grants)
	}
	pass := &scan{ended: func(ctx context.Context, keys []fga.TupleKey) ([]fga.TupleKey, error) {
		stale, err := s.stale(ctx, keys)
		if err != nil {
			return nil, err
		}
		of, err := s.ofDeleted(ctx, keys)
		return append(stale, of...), err
	}}
	if _, err := s.scan(ctx, storeID, base, pass, time.Time{}); err != nil {
		return s.Service.Checked(ctx, err)
	}
	apps, err := s.Service.Store.ListApps(ctx)
	if err != nil {
		return err
	}
	for _, a := range apps {
		s.writeModel(ctx, a)
	}
	s.Service.log().Info("permissions synced in full", "members", members, "workspaces", workspaces, "grants", grants,
		"stale_removed", pass.removed)
	return s.Service.Store.SetFGACursor(ctx, &cursor)
}

// tuples are what facts are in OpenFGA.
func tuples(f store.AccessFacts) []fga.TupleKey {
	out := make([]fga.TupleKey, 0, len(f.Members)+len(f.Workspaces)+len(f.Grants)+len(f.Groups))
	for _, m := range f.Members {
		out = append(out, memberTuple(m))
	}
	for _, w := range f.Workspaces {
		out = append(out, workspaceTuple(w))
	}
	for _, g := range f.Grants {
		out = append(out, grantTuple(g, g.Role))
	}
	for _, g := range f.Groups {
		out = append(out, groupTuple(g))
	}
	return out
}

// write sends any number of tuples to write or delete, as many at a time as OpenFGA takes.
func (s *Syncer) write(ctx context.Context, storeID, model string, writes, deletes []fga.TupleKey) error {
	for len(writes)+len(deletes) > 0 {
		w := min(len(writes), fga.MaxWrite)
		d := min(len(deletes), fga.MaxWrite-w)
		if err := s.Service.Client.Write(ctx, storeID, model, writes[:w], deletes[:d]); err != nil {
			return err
		}
		writes, deletes = writes[w:], deletes[d:]
	}
	return nil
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

// fact adds what a tuple the sync keeps (maturas) says to f. What cannot be read is left out: no fact has that tuple.
func fact(k fga.TupleKey, f *store.AccessFacts) {
	typ, object, _ := strings.Cut(k.Object, ":")
	tenant, object, _ := strings.Cut(object, "/")
	tid, err := uuid.Parse(tenant)
	if err != nil {
		return
	}
	// the subject's id: a person's (user:T/U), or a group's whose members hold a grant (group:T/G#member)
	kind, user, _ := strings.Cut(k.User, ":")
	_, user, _ = strings.Cut(user, "/")
	subject, serr := uuid.Parse(strings.TrimSuffix(user, "#member"))
	switch typ {
	case "tenant":
		if serr == nil {
			f.Members = append(f.Members, store.Membership{TenantID: tid, UserID: subject, TenantRole: k.Relation})
		}
	case "workspace":
		if id, err := uuid.Parse(object); err == nil {
			f.Workspaces = append(f.Workspaces, store.Workspace{TenantID: tid, ID: id})
		}
	case "group":
		if id, err := uuid.Parse(object); err == nil && serr == nil {
			f.Groups = append(f.Groups, store.SCIMGroupMember{TenantID: tid, GroupID: id, UserID: subject})
		}
	case "role":
		app, role, _ := strings.Cut(object, "/")
		g := store.Grant{TenantID: tid, AppSlug: app, SubjectType: kind, SubjectID: subject}
		var in string
		if g.Role, in, _ = strings.Cut(role, "@"); in != "" { // role names have no @
			id, err := uuid.Parse(in)
			if err != nil {
				return
			}
			g.WorkspaceID = &id
		}
		if serr == nil {
			f.Grants = append(f.Grants, g)
		}
	}
}

// stale returns those of the tuples that the sync keeps from Matura's records and that no record says now.
func (s *Syncer) stale(ctx context.Context, keys []fga.TupleKey) ([]fga.TupleKey, error) {
	var kept []fga.TupleKey
	var said store.AccessFacts
	for _, k := range keys {
		if maturas(k) {
			kept = append(kept, k)
			fact(k, &said)
		}
	}
	now, err := s.Service.Store.CurrentFGAFacts(ctx, said)
	if err != nil {
		return nil, err
	}
	current := map[fga.TupleKey]bool{}
	for _, k := range tuples(now) {
		current[k] = true
	}
	return slices.DeleteFunc(kept, func(k fga.TupleKey) bool { return current[k] }), nil
}

// ofDeleted returns those of the tuples, whoever wrote them, that are about organisations deleted or being deleted.
func (s *Syncer) ofDeleted(ctx context.Context, keys []fga.TupleKey) ([]fga.TupleKey, error) {
	of := make([]uuid.UUID, len(keys))
	seen := map[uuid.UUID]bool{}
	for i, k := range keys {
		_, object, _ := strings.Cut(k.Object, ":")
		tenant, _, _ := strings.Cut(object, "/")
		if id, err := uuid.Parse(tenant); err == nil && fga.InTenant(k.Object, id) {
			of[i], seen[id] = id, true
		}
	}
	deleted, err := s.Service.Store.DeletedTenants(ctx, slices.Collect(maps.Keys(seen)))
	if err != nil {
		return nil, err
	}
	var out []fga.TupleKey
	for i, k := range keys {
		if of[i] != uuid.Nil && slices.Contains(deleted, of[i]) {
			out = append(out, k)
		}
	}
	return out, nil
}

// scan is a pass over every tuple of the store that deletes some of them. OpenFGA cannot read by type or id prefix
// alone.
type scan struct {
	ended   func(context.Context, []fga.TupleKey) ([]fga.TupleKey, error) // those of the tuples to delete
	token   string
	read    []fga.TupleKey        // not looked up yet
	found   map[fga.TupleKey]bool // to delete; a set, since OpenFGA refuses a write that names a tuple twice
	again   bool                  // some were deleted before the pass was over
	removed int
}

// How many tuples a pass looks up in the database at a time, and how many to delete it gathers before it deletes them
// (variables for tests).
var (
	scanLooksUp = 1000
	scanHolds   = 10000
)

// scan goes on with a pass until it is over (true) or, when until is set, that time has come. Tuples are deleted after
// the pass: with some datastores the pages would shift meanwhile. One that finds more than it holds deletes them on the
// way, and then passes again.
func (s *Syncer) scan(ctx context.Context, storeID, base string, p *scan, until time.Time) (bool, error) {
	if p.found == nil {
		p.found = map[fga.TupleKey]bool{}
	}
	for {
		page, next, err := s.Service.Client.Read(ctx, storeID, nil, p.token)
		if err != nil {
			return false, err
		}
		p.read = append(p.read, page...)
		if next == "" || len(p.read) >= scanLooksUp {
			ended, err := p.ended(ctx, p.read)
			if err != nil {
				return false, err
			}
			for _, k := range ended {
				p.found[k] = true
			}
			p.read = p.read[:0]
		}
		if next == "" || len(p.found) >= scanHolds {
			// deletes are not checked against a model's types, so the base model serves for apps' tuples too
			if err := s.write(ctx, storeID, base, nil, slices.Collect(maps.Keys(p.found))); err != nil {
				return false, err
			}
			p.removed += len(p.found)
			clear(p.found)
			if next == "" && !p.again {
				return true, nil
			}
			p.again = next != ""
		}
		p.token = next
		if !until.IsZero() && time.Now().After(until) {
			return false, nil
		}
	}
}

// sweepTime is how long a round may go on with the pass for deleted organisations: changes wait for it.
const sweepTime = 500 * time.Millisecond

// sweepDeleted goes on with the pass that deletes every tuple of organisations deleted or being deleted. One pass does
// for all of them.
func (s *Syncer) sweepDeleted(ctx context.Context) error {
	storeID, base, err := s.Service.Ready(ctx)
	if err != nil {
		return err
	}
	if s.sweep == nil {
		s.sweep, s.purged = &scan{ended: s.ofDeleted}, false
	}
	done, err := s.scan(ctx, storeID, base, s.sweep, time.Now().Add(sweepTime))
	if err != nil {
		var refused *fga.Error
		if errors.As(err, &refused) { // perhaps the position: begin again
			s.sweep = nil
		}
		return s.Service.Checked(ctx, err)
	}
	if !done {
		return nil
	}
	s.Service.log().Info("permissions of deleted organisations removed", "tuples", s.sweep.removed)
	if err := s.Service.Store.FGASwept(ctx); err != nil {
		return err
	}
	s.sweep, s.due = nil, false
	if s.purged { // meanwhile
		s.purged = false
		_, err = s.Service.Store.RequestFGASweep(ctx, s.sweepEvery())
	}
	return err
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
	var at store.FactPos
	for more := true; more; {
		var grants []store.Grant
		if grants, at, more, err = s.Service.Store.RoleGrantsPage(ctx, app.ID, p.Role.Name, at, s.batch()); err != nil {
			return err
		}
		var writes, deletes []fga.TupleKey
		for _, g := range grants {
			writes, deletes = append(writes, grantTuple(g, g.Role)), append(deletes, grantTuple(g, p.Previous))
		}
		if err := s.write(ctx, storeID, base, writes, deletes); err != nil {
			return err
		}
	}
	return nil
}

// purgeTenant deletes the tuples of a deleted tenant that its records in the database tell. What its apps wrote, and the
// tuples of records already gone, are left to a pass over the whole store (sweepDeleted), of which there is one an hour
// at most however many tenants are deleted; apps are refused every question about them from the start.
func (s *Syncer) purgeTenant(ctx context.Context, storeID, base string, tid uuid.UUID) error {
	var at store.FactPos
	for more := true; more; {
		var facts store.AccessFacts
		var err error
		if facts, at, more, err = s.Service.Store.FGAFactsPage(ctx, tid, at, s.batch()); err != nil {
			return err
		}
		if err := s.write(ctx, storeID, base, nil, tuples(facts)); err != nil {
			return err
		}
	}
	due, err := s.Service.Store.RequestFGASweep(ctx, s.sweepEvery())
	if err != nil {
		return err
	}
	s.purged, s.due = s.sweep != nil, s.due || due
	s.Service.log().Info("permissions of a deleted tenant removed", "tenant", tid)
	return nil
}
