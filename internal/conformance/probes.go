// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// The cross-organisation probes (isolation audit §5.2). Every probe is what a person holding a valid token of
// organisation B, and nothing else, would try against organisation A's records. They run for every resource of the
// manifest, with the kit's own issuer and throw-away organisations; a pass is about the instance tested, at that time.

// chainKey names the parent records made for one principal and one resource.
type chainKey struct {
	p   *principal
	res string
}

type chainResult struct {
	vars vars
	err  error
}

// chain makes the parent records r lives in for p (a grandparent first) and returns the placeholders that name them.
// A resource without a parent has none.
func (c *Checker) chain(ctx context.Context, p *principal, r Resource) (vars, error) {
	if r.Parent == "" {
		return nil, nil
	}
	k := chainKey{p, r.Name}
	if got, ok := c.chains[k]; ok {
		return got.vars, got.err
	}
	vs, err := c.makeChain(ctx, p, r)
	c.chains[k] = chainResult{vs, err}
	return vs, err
}

func (c *Checker) makeChain(ctx context.Context, p *principal, r Resource) (vars, error) {
	parent, _ := c.cfg.Manifest.Conformance.Resource(r.Parent)
	up, err := c.chain(ctx, p, parent)
	if err != nil {
		return nil, err
	}
	res := c.call(ctx, parent.Create, c.token(p, c.perms), newMarker(), "", up)
	if !res.is2xx() {
		return nil, fmt.Errorf("tenant %s could not create a %s record to put %s records in: %s", p.label, parent.Name,
			r.Name, res.describe())
	}
	id, err := recordID(res.body)
	if err != nil {
		return nil, fmt.Errorf("%s create: %w", parent.Name, err)
	}
	out := vars{}
	for k, v := range up {
		out[k] = v
	}
	out[parent.Name+"_id"], out["parent_id"] = id, id
	return out, nil
}

// vars are the parent placeholders of p's records of r, as prepare made them.
func (c *Checker) vars(p *principal, r Resource) vars { return c.chains[chainKey{p, r.Name}].vars }

// prepare makes the parent records of a nested resource for A and B. When it cannot, the resource is not tried further:
// its endpoints have no parent to be called with.
func (c *Checker) prepare(ctx context.Context, r Resource) {
	if r.Parent == "" {
		return
	}
	for _, p := range []*principal{c.a, c.b} {
		if _, err := c.chain(ctx, p, r); err != nil {
			c.add("setup/"+r.Name+"/parent", "setup", r.Name+" needs a "+r.Parent+" record in each tenant", Fail, err.Error())
			c.broken[r.Name] = true
			return
		}
	}
}

// working are the resources the later checks run for.
func (c *Checker) working() []Resource {
	var out []Resource
	for _, r := range c.cfg.Manifest.Conformance.Resources {
		if !c.broken[r.Name] {
			out = append(out, r)
		}
	}
	return out
}

// ---- what B was told ----

type seenResponse struct {
	res  response
	sent map[string]bool // values B itself put in the call: an answer may repeat them
}

// noteB keeps an answer that went to tenant B, for the error-text probe.
func (c *Checker) noteB(res response, sent []string) {
	m := map[string]bool{}
	for _, s := range sent {
		m[s] = true
	}
	c.seen = append(c.seen, seenResponse{res: res, sent: m})
}

// sentValues are the values a call carries: its headers and query, its placeholders and the extra ones.
func sentValues(o reqOpts, vs vars, extra ...string) []string {
	out := append([]string(nil), extra...)
	for _, v := range vs {
		out = append(out, v)
	}
	for _, h := range o.header {
		out = append(out, h...)
	}
	for _, q := range o.query {
		out = append(out, q...)
	}
	return out
}

// callB is a call by tenant B's token that the error-text probe will look at.
func (c *Checker) callB(ctx context.Context, e Endpoint, marker, id string, vs vars, o reqOpts, extra ...string) response {
	res := c.send(ctx, e, c.token(c.b, c.perms), marker, id, vs, o)
	c.noteB(res, sentValues(o, vs, append(extra, id, marker)...))
	return res
}

// ---- records made for the probes ----

type record struct {
	marker, id string
	ok         bool
	why        string
}

// fresh has p make a record of r with its own marker. Tenant A's values are remembered as what B must never be told.
func (c *Checker) fresh(ctx context.Context, r Resource, p *principal) record {
	vs := c.vars(p, r)
	if p != c.a {
		if got, err := c.chain(ctx, p, r); err == nil {
			vs = got
		}
	}
	rec := record{marker: newMarker()}
	res := c.call(ctx, r.Create, c.token(p, c.perms), rec.marker, "", vs)
	if !res.is2xx() {
		rec.why = "tenant " + p.label + " could not create a record: " + res.describe()
		return rec
	}
	id, err := recordID(res.body)
	if err != nil {
		rec.why = err.Error()
	}
	rec.id, rec.ok = id, true
	if p == c.a {
		c.hidden[rec.marker] = "the marker of A's record"
		if id != "" {
			c.hidden[id] = "the id of A's record"
		}
		for k, v := range vs {
			if k == "parent_id" {
				continue
			}
			c.hidden[v] = "the id of A's " + strings.TrimSuffix(k, "_id")
		}
		if v := vs["parent_id"]; v != "" {
			c.hidden[v] = "the id of A's parent record"
		}
	}
	return rec
}

func (c *Checker) probeCheck(r Resource, key, title string, bad []string, ok string) {
	reason := ok
	if len(bad) > 0 {
		reason = strings.Join(bad, "; ")
	}
	c.check("probe/"+r.Name+"/"+key, "probes", r.Name+": "+title, len(bad) == 0, reason)
}

// probeSkip is a probe the kit could not make although the manifest gives what it needs.
func (c *Checker) probeSkip(r Resource, key, title, why string) {
	c.missed("probe/"+r.Name+"/"+key, "probes", r.Name+": "+title, why)
}

// probeUnasked is a probe the manifest gives nothing to make with.
func (c *Checker) probeUnasked(r Resource, key, title, why string) {
	c.add("probe/"+r.Name+"/"+key, "probes", r.Name+": "+title, Skip, why)
}

// crossProbes runs every probe for r.
func (c *Checker) crossProbes(ctx context.Context, r Resource) {
	c.seen = nil
	c.hidden = map[string]string{
		c.a.tenantID: "tenant A's id", c.a.slug: "tenant A's slug", c.a.wid: "tenant A's workspace id",
		c.a.userID: "A's user id", c.a.email: "A's email", c.a.name: "A's user name", "Conformance Tenant A": "tenant A's name",
		c.a.grantID: "A's grant id",
	}
	c.swappedTenant(ctx, r)
	c.bodyOrganisation(ctx, r)
	if r.Parent != "" {
		c.foreignParent(ctx, r)
	}
	c.searchAndExport(ctx, r)
	c.plainRefusals(ctx, r)
	c.memberOfBoth(ctx, r)
	c.expiredOnEveryVerb(ctx, r)
	c.guessableIDs(ctx, r)
	c.errorTexts(r)
}

// ---- swapped tenant headers and parameters ----

var (
	tenantHeaders = []string{"X-Org-Id", "X-Tenant-Id", "X-Tenant", "X-Matura-Tenant", "X-Organization-Id", "X-Organisation-Id",
		"Tenant-Id", "X_Org_Id", "X_Tenant_Id", "X_Matura_Tenant"}
	tenantParams = []string{"tenant", "tenant_id", "org_id", "org", "organization_id", "organisation_id", "matura_tenant", "tid"}
)

type swap struct {
	name string
	o    reqOpts
}

// swaps are B's calls dressed as A's: tenant A's id, then its slug, in every header and then in every query parameter.
func (c *Checker) swaps() []swap {
	var out []swap
	for _, val := range []struct{ kind, v string }{{"id", c.a.tenantID}, {"slug", c.a.slug}} {
		h := http.Header{}
		for _, n := range tenantHeaders {
			h[http.CanonicalHeaderKey(n)] = []string{val.v}
		}
		q := url.Values{}
		for _, n := range tenantParams {
			q.Set(n, val.v)
		}
		out = append(out, swap{"headers with A's " + val.kind, reqOpts{header: h}},
			swap{"query parameters with A's " + val.kind, reqOpts{query: q}})
	}
	return out
}

func distinct(a, b vars) []vars {
	if len(a) == len(b) {
		same := true
		for k, v := range a {
			if b[k] != v {
				same = false
			}
		}
		if same {
			return []vars{a}
		}
	}
	return []vars{a, b}
}

// swappedTenant sends B's token with A's organisation named in the places an app might read it from, on list, read,
// update and delete. Never A's marker, and A's record is left as it was.
func (c *Checker) swappedTenant(ctx context.Context, r Resource) {
	va, vb := c.vars(c.a, r), c.vars(c.b, r)
	rec := c.fresh(ctx, r, c.a)
	const sayWhat = " with A's organisation named in headers and query parameters, B's token"
	const readTitle = "read by A's id" + sayWhat + " → 403 or 404"
	writeTitle := func(key string) string {
		return key + " of A's record" + sayWhat + " → 403 or 404, record unchanged"
	}
	writes := []struct {
		key string
		ep  *Endpoint
	}{{"update", r.Update}, {"delete", r.Delete}}
	if !rec.ok {
		c.probeSkip(r, "swapped-tenant-list", "B's token with A's organisation in headers and parameters", rec.why)
		if r.Read != nil {
			c.probeSkip(r, "swapped-tenant-read", readTitle, rec.why)
		} else {
			c.probeUnasked(r, "swapped-tenant-read", readTitle, notDeclared("read"))
		}
		for _, w := range writes {
			if w.ep != nil {
				c.probeSkip(r, "swapped-tenant-"+w.key, writeTitle(w.key), rec.why)
			} else {
				c.probeUnasked(r, "swapped-tenant-"+w.key, writeTitle(w.key), notDeclared(w.key))
			}
		}
		return
	}
	var bad []string
	for _, sw := range c.swaps() {
		for _, vs := range distinct(vb, va) {
			res := c.callB(ctx, r.List, rec.marker, "", vs, sw.o, c.a.tenantID, c.a.slug)
			if res.err != nil || bytes.Contains(res.body, []byte(rec.marker)) {
				bad = append(bad, "list, "+sw.name+": "+res.describe()+", and A's record is in the answer")
			}
		}
	}
	c.probeCheck(r, "swapped-tenant-list", "list"+sayWhat+" never shows A's record", bad, "A's marker never appeared")

	switch {
	case r.Read == nil:
		c.probeUnasked(r, "swapped-tenant-read", readTitle, notDeclared("read"))
	case rec.id == "":
		c.probeSkip(r, "swapped-tenant-read", readTitle, rec.why)
	default:
		bad = nil
		for _, sw := range c.swaps() {
			res := c.callB(ctx, *r.Read, rec.marker, rec.id, va, sw.o, c.a.tenantID, c.a.slug)
			if !isNotFound(res) || bytes.Contains(res.body, []byte(rec.marker)) {
				bad = append(bad, "read, "+sw.name+": "+res.describe()+want(isNotFound(res), "403 or 404"))
			}
		}
		c.probeCheck(r, "swapped-tenant-read", readTitle, bad, "refused every time")
	}
	for _, w := range writes {
		if w.ep == nil {
			c.probeUnasked(r, "swapped-tenant-"+w.key, writeTitle(w.key), notDeclared(w.key))
			continue
		}
		bad = nil
		seen := false
		for _, sw := range c.swaps() {
			one := c.fresh(ctx, r, c.a)
			if !one.ok || one.id == "" {
				bad = append(bad, w.key+", "+sw.name+": no record to try: "+one.why)
				continue
			}
			t := c.tryWrite(ctx, r, *w.ep, one.marker, newMarker(), one.id, va, va, c.token(c.b, c.perms), sw.o, isNotFound)
			seen = seen || t.seen
			if !t.refusal || (t.seen && !t.intact) {
				bad = append(bad, w.key+", "+sw.name+": "+t.describe(t.refusal)+changedNote(t))
			}
		}
		c.probeCheck(r, "swapped-tenant-"+w.key, writeTitle(w.key), bad,
			"refused every time"+unseenNote(seen))
	}
}

func changedNote(t writeTry) string {
	if t.seen && !t.intact {
		return "; and A's record was not as A left it afterwards (" + t.after + ")"
	}
	return ""
}

func unseenNote(seen bool) string {
	if seen {
		return ", record unchanged"
	}
	return " (A could not see its record by read or list, so a change was not looked for)"
}

// ---- the organisation in the body ----

var bodyOrgFields = []string{"tenant_id", "tenantId", "tid", "org_id", "orgId", "organization_id", "organisation_id", "tenant",
	"org", "organization", "organisation", "matura_tenant", "owner_org_id", "workspace_id"}

// bodyOrganisation has B create a record that names A's organisation in likely fields. It must be refused, or be B's:
// A's list never holds it.
func (c *Checker) bodyOrganisation(ctx context.Context, r Resource) {
	const key, title = "body-organisation", "B creates a record naming A's organisation in its body: refused, or not in A's list"
	probe := []byte(strings.ReplaceAll(string(r.Create.Body), "{{marker}}", "x"))
	var obj map[string]any
	if len(probe) == 0 || json.Unmarshal(probe, &obj) != nil || obj == nil {
		c.probeUnasked(r, key, title, "the create body is not a JSON object")
		return
	}
	va, vb := c.vars(c.a, r), c.vars(c.b, r)
	var bad []string
	for _, val := range []struct{ kind, v string }{{"id", c.a.tenantID}, {"slug", c.a.slug}} {
		marker := newMarker()
		setOrg := func(b []byte) []byte {
			var m map[string]any
			if json.Unmarshal(b, &m) != nil || m == nil {
				return b
			}
			for _, f := range bodyOrgFields {
				if _, has := m[f]; !has {
					m[f] = val.v
				}
			}
			out, err := json.Marshal(m)
			if err != nil {
				return b
			}
			return out
		}
		res := c.callB(ctx, r.Create, marker, "", vb, reqOpts{body: setOrg}, c.a.tenantID, c.a.slug)
		where := c.call(ctx, r.List, c.token(c.a, c.perms), marker, "", va)
		if !where.is2xx() {
			bad = append(bad, "A's list could not be read afterwards: "+where.describe())
		} else if bytes.Contains(where.body, []byte(marker)) {
			bad = append(bad, "with A's "+val.kind+" in the body B's create answered "+res.describe()+", and the record is in A's list")
		}
	}
	c.probeCheck(r, key, title, bad, "A's list never held B's record")
}

// ---- a parent of another organisation ----

// foreignParent has B work under A's parent record, and reach A's record by id under B's own parent.
func (c *Checker) foreignParent(ctx context.Context, r Resource) {
	va, vb := c.vars(c.a, r), c.vars(c.b, r)
	ta := c.token(c.a, c.perms)
	rec := c.fresh(ctx, r, c.a)
	if !rec.ok {
		for _, k := range []string{"foreign-parent-create", "foreign-parent-list", "foreign-parent-id"} {
			c.probeSkip(r, k, "B under A's parent record", rec.why)
		}
		return
	}

	marker := newMarker()
	res := c.callB(ctx, r.Create, marker, "", va, reqOpts{})
	in := c.call(ctx, r.List, ta, marker, "", va)
	var bad []string
	if res.is2xx() {
		bad = append(bad, "B's create under A's parent answered "+res.describe()+", want 403 or 404")
	}
	if !in.is2xx() {
		bad = append(bad, "A's list could not be read afterwards: "+in.describe())
	} else if bytes.Contains(in.body, []byte(marker)) {
		bad = append(bad, "A's parent now has the child B made")
	}
	c.probeCheck(r, "foreign-parent-create", "B creates a record under A's parent → 403 or 404, A's parent gains no child", bad,
		res.describe()+", A's parent has no new child")

	res = c.callB(ctx, r.List, rec.marker, "", va, reqOpts{})
	bad = nil
	if res.err != nil || bytes.Contains(res.body, []byte(rec.marker)) {
		bad = append(bad, "B's list of A's parent's children answered "+res.describe()+" and shows A's record")
	}
	c.probeCheck(r, "foreign-parent-list", "B lists A's parent's children → never A's records", bad, res.describe())

	const byID = "A's record by id under B's own parent: read, update, delete → 403 or 404, record unchanged"
	if r.Read == nil && r.Update == nil && r.Delete == nil {
		c.probeUnasked(r, "foreign-parent-id", byID, `not declared in the manifest: the resource has no "read", "update" or `+
			`"delete" endpoint in conformance.resources`)
		return
	}
	if rec.id == "" {
		c.probeSkip(r, "foreign-parent-id", byID, rec.why)
		return
	}
	bad = nil
	if r.Read != nil {
		res = c.callB(ctx, *r.Read, rec.marker, rec.id, vb, reqOpts{})
		if !isNotFound(res) || bytes.Contains(res.body, []byte(rec.marker)) {
			bad = append(bad, "read of A's record under B's parent: "+res.describe()+want(isNotFound(res), "403 or 404"))
		}
	}
	for _, w := range []struct {
		key string
		ep  *Endpoint
	}{{"update", r.Update}, {"delete", r.Delete}} {
		if w.ep == nil {
			continue
		}
		one := c.fresh(ctx, r, c.a)
		if !one.ok || one.id == "" {
			bad = append(bad, w.key+": no record to try: "+one.why)
			continue
		}
		t := c.tryWrite(ctx, r, *w.ep, one.marker, newMarker(), one.id, va, vb, c.token(c.b, c.perms), reqOpts{}, isNotFound)
		if !t.refusal || (t.seen && !t.intact) {
			bad = append(bad, w.key+" of A's record under B's parent: "+t.describe(t.refusal)+changedNote(t))
		}
	}
	c.probeCheck(r, "foreign-parent-id", byID, bad, "refused every time")
}

// ---- search and export ----

func (c *Checker) searchAndExport(ctx context.Context, r Resource) {
	if r.Search == nil && r.Export == nil {
		return
	}
	rec := c.fresh(ctx, r, c.a)
	va, vb := c.vars(c.a, r), c.vars(c.b, r)
	ta := c.token(c.a, c.perms)
	for _, e := range []struct {
		key string
		ep  *Endpoint
	}{{"search", r.Search}, {"export", r.Export}} {
		if e.ep == nil {
			continue
		}
		if !rec.ok {
			c.probeSkip(r, e.key+"-own", "A's "+e.key, rec.why)
			c.probeSkip(r, e.key+"-other", "B's "+e.key, rec.why)
			continue
		}
		own := c.call(ctx, *e.ep, ta, rec.marker, rec.id, va)
		ok := own.is2xx() && bytes.Contains(own.body, []byte(rec.marker))
		c.check("probe/"+r.Name+"/"+e.key+"-own", "probes", r.Name+": A's "+e.key+" finds A's record", ok, listReason(own, ok, true))

		var bad []string
		for _, vs := range distinct(vb, va) {
			res := c.callB(ctx, *e.ep, rec.marker, rec.id, vs, reqOpts{})
			if res.err != nil || bytes.Contains(res.body, []byte(rec.marker)) {
				bad = append(bad, res.describe()+", and the answer holds A's marker: B can "+e.key+" A's records")
			}
		}
		c.probeCheck(r, e.key+"-other", "B's "+e.key+" never contains A's record", bad, "A's marker absent")
	}
}

// plainRefusals has B ask for A's record by id, and write to it, with nothing but its own token: the plain refusals whose
// texts the error-text probe reads.
func (c *Checker) plainRefusals(ctx context.Context, r Resource) {
	va, vb := c.vars(c.a, r), c.vars(c.b, r)
	rec := c.fresh(ctx, r, c.a)
	if !rec.ok || rec.id == "" {
		return
	}
	if r.Read != nil {
		c.callB(ctx, *r.Read, rec.marker, rec.id, va, reqOpts{})
		c.callB(ctx, *r.Read, rec.marker, rec.id, vb, reqOpts{})
	}
	for _, ep := range []*Endpoint{r.Update, r.Delete} {
		if ep == nil {
			continue
		}
		one := c.fresh(ctx, r, c.a)
		if one.ok && one.id != "" {
			c.tryWrite(ctx, r, *ep, one.marker, newMarker(), one.id, va, va, c.token(c.b, c.perms), reqOpts{}, isNotFound)
		}
	}
}

// ---- one person in two organisations ----

// pair is one person who is a member of both tenant A and tenant B.
type pair struct {
	ua, ub *principal
	err    error
}

// personInBoth makes the person (once). With a webhook path they are known to the app by signed events.
func (c *Checker) personInBoth(ctx context.Context) *pair {
	if c.pair != nil {
		return c.pair
	}
	user, short := uuid.NewString(), randomHex(4)
	uver := c.nextVersion()
	mk := func(base *principal, label string) *principal {
		q := *base
		q.label, q.userID, q.uver = label, user, uver
		q.email, q.name = "user-u-"+short+"@conformance.test", "Conformance User U"
		q.grantID, q.mver, q.gver = uuid.NewString(), c.nextVersion(), c.nextVersion()
		return &q
	}
	p := &pair{ua: mk(c.a, "UA"), ub: mk(c.b, "UB")}
	c.pair = p
	if c.cfg.Manifest.Conformance.WebhookPath == "" {
		return p
	}
	send := func(evs []seedEvent) bool {
		for _, e := range evs {
			id, body := c.event(e.typ, e.subject, e.tenantID, e.object, e.version, e.payload)
			if res := c.postSigned(ctx, id, body); !res.is2xx() {
				p.err = fmt.Errorf("%s: %s, want 2xx", e.typ, res.describe())
				return false
			}
		}
		return true
	}
	if send(c.seedEvents(p.ua)[2:]) {
		send(c.seedEvents(p.ub)[3:])
	}
	return p
}

// memberOfBoth has one person ask as A, then as B, then as A again: each answer holds only that organisation's records.
func (c *Checker) memberOfBoth(ctx context.Context, r Resource) {
	const key, title = "member-of-both", "one person in A and B sees only the organisation their token names, asking A, B, A"
	p := c.personInBoth(ctx)
	if p.err != nil {
		c.add("probe/"+r.Name+"/"+key, "probes", r.Name+": "+title, Fail, "the person could not be added to both tenants: "+p.err.Error())
		return
	}
	va, err1 := c.chain(ctx, p.ua, r)
	vb, err2 := c.chain(ctx, p.ub, r)
	if err1 != nil || err2 != nil {
		c.add("probe/"+r.Name+"/"+key, "probes", r.Name+": "+title, Fail, fmt.Sprint("the person could not make a parent record: ", err1, err2))
		return
	}
	ra, rb := c.freshAs(ctx, r, p.ua, va), c.freshAs(ctx, r, p.ub, vb)
	if !ra.ok || !rb.ok {
		c.probeSkip(r, key, title, ra.why+rb.why)
		return
	}
	ta, tb := c.token(p.ua, c.perms), c.token(p.ub, c.perms)
	var bad []string
	look := func(round, tenant string, tok string, vs vars, mine, theirs record) {
		res := c.call(ctx, r.List, tok, mine.marker, "", vs)
		switch {
		case !res.is2xx():
			bad = append(bad, round+": list as "+tenant+" answered "+res.describe())
		case !bytes.Contains(res.body, []byte(mine.marker)):
			bad = append(bad, round+": the list as "+tenant+" lacks "+tenant+"'s own record")
		case bytes.Contains(res.body, []byte(theirs.marker)):
			bad = append(bad, round+": the list as "+tenant+" holds the other organisation's record")
		}
		if r.Read != nil && theirs.id != "" {
			res = c.call(ctx, *r.Read, tok, theirs.marker, theirs.id, vs)
			if !isNotFound(res) || bytes.Contains(res.body, []byte(theirs.marker)) {
				bad = append(bad, round+": reading the other organisation's record as "+tenant+": "+res.describe())
			}
		}
	}
	look("first A", "A", ta, va, ra, rb)
	look("then B", "B", tb, vb, rb, ra)
	look("A again", "A", ta, va, ra, rb)
	c.probeCheck(r, key, title, bad, "each token saw its own organisation only")
}

// freshAs has p make a record with the parent placeholders vs.
func (c *Checker) freshAs(ctx context.Context, r Resource, p *principal, vs vars) record {
	rec := record{marker: newMarker()}
	res := c.call(ctx, r.Create, c.token(p, c.perms), rec.marker, "", vs)
	if !res.is2xx() {
		rec.why = "tenant " + p.label + " could not create a record: " + res.describe()
		return rec
	}
	id, _ := recordID(res.body)
	rec.id, rec.ok = id, true
	return rec
}

// removedFromOne removes the person from B only: B refuses their still-valid token, and A still serves it.
func (c *Checker) removedFromOne(ctx context.Context) {
	const id, g = "probe/membership-removed-from-one", "probes"
	const title = "a person removed from B is refused in B and still served in A → 401 or 403; 2xx"
	conf := c.cfg.Manifest.Conformance
	if !conf.EnforcesMembership {
		c.add(id, g, title, Skip, "conformance.enforces_membership is not set in the manifest")
		return
	}
	rs := c.working()
	p := c.personInBoth(ctx)
	if p.err != nil {
		c.add(id, g, title, Fail, "the person could not be added to both tenants: "+p.err.Error())
		return
	}
	tokenA, tokenB := c.token(p.ua, c.perms), c.token(p.ub, c.perms)
	for _, r := range rs {
		va, err1 := c.chain(ctx, p.ua, r)
		vb, err2 := c.chain(ctx, p.ub, r)
		if err1 != nil || err2 != nil {
			c.add(id, g, title, Fail, fmt.Sprint("before the removal: ", err1, err2))
			return
		}
		if a, b := c.call(ctx, r.List, tokenA, "", "", va), c.call(ctx, r.List, tokenB, "", "", vb); !a.is2xx() || !b.is2xx() {
			c.add(id, g, title, Fail, "before the removal "+r.Name+" list answered "+a.describe()+" in A and "+b.describe()+" in B, want 2xx")
			return
		}
	}
	v := c.nextVersion()
	now := c.cfg.Now().UTC().Format(time.RFC3339)
	eid, body := c.event("matura.membership.removed", "tenants/"+p.ub.tenantID+"/members/"+p.ub.userID, p.ub.tenantID,
		"membership", v, map[string]any{"tenant_id": p.ub.tenantID, "user_id": p.ub.userID, "tenant_role": p.ub.tenantRole,
			"status": "removed", "joined_at": now, "version": v, "updated_at": now})
	if res := c.postSigned(ctx, eid, body); !res.is2xx() {
		c.add(id, g, title, Fail, "matura.membership.removed: "+res.describe()+", want 2xx")
		return
	}
	var bad []string
	for _, r := range rs {
		va, _ := c.chain(ctx, p.ua, r)
		vb, _ := c.chain(ctx, p.ub, r)
		if res := c.call(ctx, r.List, tokenB, "", "", vb); !refused(res) {
			bad = append(bad, r.Name+" list in B after the removal: "+res.describe()+", want 401 or 403")
		}
		if res := c.call(ctx, r.List, tokenA, "", "", va); !res.is2xx() {
			bad = append(bad, r.Name+" list in A, where the person is still a member: "+res.describe()+", want 2xx")
		}
	}
	reason := "B refused the removed person, A still served them"
	if len(bad) > 0 {
		reason = strings.Join(bad, "; ")
	}
	c.check(id, g, title, len(bad) == 0, reason)
}

// ---- expired tokens on every verb ----

func is401(r response) bool { return r.err == nil && r.status == http.StatusUnauthorized }

func (c *Checker) expiredOnEveryVerb(ctx context.Context, r Resource) {
	const key, title = "expired-token", "an expired token is refused on create, read, update and delete → 401, nothing changed"
	va := c.vars(c.a, r)
	now := c.cfg.Now()
	expired := c.token(c.a, c.perms, func(m jwt.MapClaims) {
		m["iat"] = now.Add(-20 * time.Minute).Unix()
		m["exp"] = now.Add(-10 * time.Minute).Unix()
	})
	rec := c.fresh(ctx, r, c.a)
	if !rec.ok {
		c.probeSkip(r, key, title, rec.why)
		return
	}
	var bad []string
	if res := c.call(ctx, r.Create, expired, newMarker(), "", va); !is401(res) {
		bad = append(bad, "create: "+res.describe()+", want 401")
	}
	if r.Read != nil && rec.id != "" {
		if res := c.call(ctx, *r.Read, expired, rec.marker, rec.id, va); !is401(res) {
			bad = append(bad, "read: "+res.describe()+", want 401")
		}
	}
	for _, w := range []struct {
		key string
		ep  *Endpoint
	}{{"update", r.Update}, {"delete", r.Delete}} {
		if w.ep == nil || rec.id == "" {
			continue
		}
		one := c.fresh(ctx, r, c.a)
		if !one.ok || one.id == "" {
			bad = append(bad, w.key+": no record to try: "+one.why)
			continue
		}
		t := c.tryWrite(ctx, r, *w.ep, one.marker, newMarker(), one.id, va, va, expired, reqOpts{}, is401)
		if !t.refusal || (t.seen && !t.intact) {
			bad = append(bad, w.key+": "+t.res.describe()+want(t.refusal, "401")+changedNote(t))
		}
	}
	c.probeCheck(r, key, title, bad, "401 every time")
}

// ---- guessable ids ----

// guessableIDs warns about ids that are small numbers in sequence: they invite a person to count. It never fails a run.
func (c *Checker) guessableIDs(ctx context.Context, r Resource) {
	const key, title = "guessable-ids", "ids of new records are not small numbers in sequence"
	a, b := c.fresh(ctx, r, c.a), c.fresh(ctx, r, c.a)
	if !a.ok || !b.ok || a.id == "" || b.id == "" {
		c.probeSkip(r, key, title, "two records could not be made")
		return
	}
	x, err1 := strconv.ParseInt(a.id, 10, 64)
	y, err2 := strconv.ParseInt(b.id, 10, 64)
	if err1 == nil && err2 == nil && y > x && y-x <= 10 && y < 1<<31 {
		c.add("probe/"+r.Name+"/"+key, "probes", r.Name+": "+title, Pass,
			"warning: ids "+a.id+" and "+b.id+" are small numbers in sequence; with the organisation checks in place this is "+
				"harmless, without them a person could count through other organisations' records")
		return
	}
	c.add("probe/"+r.Name+"/"+key, "probes", r.Name+": "+title, Pass, "ids "+a.id+" and "+b.id+" are not a short counting sequence")
}

// ---- what B is told when it is refused ----

// errorTexts looks at every answer B got in the probes of r: the headers of all, and the bodies of the refusals and
// errors (the others are for the probe that asked). None may hold A's marker, name, ids or users beyond the values B sent
// itself.
func (c *Checker) errorTexts(r Resource) {
	const key, title = "error-texts", "every answer B got, error bodies and headers included, names nothing of A's"
	if len(c.seen) == 0 {
		c.probeSkip(r, key, title, "B made no calls")
		return
	}
	var bad []string
	answered := 0
	reported := map[string]bool{}
	values := make([]string, 0, len(c.hidden))
	for v := range c.hidden {
		if len(v) >= minHiddenLen { // a short number would match any text
			values = append(values, v)
		}
	}
	sort.Strings(values)
	for _, s := range c.seen {
		if s.res.err != nil {
			continue
		}
		answered++
		var hdr strings.Builder
		_ = s.res.header.Write(&hdr)
		text := hdr.String()
		if s.res.status >= 300 { // a leak in an answer B asked for is for the probe that asked
			text += "\n" + string(s.res.body)
		}
		for _, v := range values {
			if v == "" || s.sent[v] || !strings.Contains(text, v) || reported[v] {
				continue
			}
			reported[v] = true
			bad = append(bad, "an answer to B ("+strconv.Itoa(s.res.status)+") holds "+c.hidden[v]+" ("+shorten(v)+")")
		}
	}
	if answered == 0 {
		c.probeSkip(r, key, title, "the app answered none of B's calls")
		return
	}
	c.probeCheck(r, key, title, bad, strconv.Itoa(answered)+" answers looked at, none names A")
}

// minHiddenLen is how long a value of A's must be to be looked for in B's answers.
const minHiddenLen = 8

func shorten(s string) string {
	if len(s) > 40 {
		return s[:37] + "..."
	}
	return s
}
