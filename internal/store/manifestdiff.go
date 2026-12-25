// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/marunsct/Platform/internal/datamap"
)

// ApplyResult is what applying a manifest did, or with a dry run would do.
type ApplyResult struct {
	App     App  `json:"app"`
	Changed bool `json:"changed"`
	Created bool `json:"created"` // the app was not registered before
	DryRun  bool `json:"dry_run"` // nothing was stored
	// Changes are the differences between the stored manifest and the one applied, both with defaults filled in.
	Changes []ManifestChange `json:"changes"`
	// Roles is what happens to the app's roles, which are Matura's once edited there (ADR 0008).
	Roles []RoleChange `json:"roles"`
	// Warnings are what the manifest's author should know and applying does not refuse (Manifest.Warnings).
	Warnings []string `json:"warnings,omitempty"`
}

// ManifestChange is one difference between two manifests.
type ManifestChange struct {
	// Path names the setting, its parts joined by dots; an entry of a list of named things (permissions, roles,
	// services) is named by its name, as in roles.editor.permissions.
	Path   string `json:"path"`
	Action string `json:"action"` // added, changed or removed
	Before any    `json:"before,omitempty"`
	After  any    `json:"after,omitempty"`
	// Effect says what a change means beyond its value; "deletion" for a change of a data map: it changes what Matura
	// deletes or checks (ADR 0012 §3.8); "erasure" for a change of its person marks: it changes what erasing a person
	// removes (§23); "integration" for the declared profile; "webhook" for the events address.
	Effect string `json:"effect,omitempty"`
}

// EffectDeletion marks the change of a data map in a preview.
const EffectDeletion = "deletion"

// EffectErasure marks a change of a data map's person marks, person.clear lists or people block in a preview: it
// changes what erasing a person removes (ADR 0012 §23.1).
const EffectErasure = "erasure"

// Effects of the integration profile and the events address in a preview: the first changes what people are told about
// the app's protection, the second makes or changes the app's webhook endpoint when applied.
const (
	EffectIntegration = "integration"
	EffectWebhook     = "webhook"
	// EffectClaims: the claims an app's tokens carry change (auth.claims, auth.delegation); EffectLogout: the
	// back-channel logout address of the app's client changes (P5).
	EffectClaims = "claims"
	EffectLogout = "logout"
)

// effectOf names what a change of this setting means beyond its value; "" for an ordinary setting.
func effectOf(path string) string {
	switch {
	case path == "integration" || strings.HasPrefix(path, "integration."):
		return EffectIntegration
	case path == "events" || strings.HasPrefix(path, "events."):
		return EffectWebhook
	case path == "auth.claims" || strings.HasPrefix(path, "auth.claims.") || path == "auth.delegation":
		return EffectClaims
	case path == "auth.backchannel_logout_uri":
		return EffectLogout
	}
	return ""
}

// DataMapChange is a service whose data map an apply adds, changes or removes, by its hash.
type DataMapChange struct {
	Service       string   `json:"service"`
	Action        string   `json:"action"` // added, changed or removed
	OldHash       string   `json:"old_hash,omitempty"`
	NewHash       string   `json:"new_hash,omitempty"`
	OldBy         string   `json:"old_by,omitempty"`
	NewBy         string   `json:"new_by,omitempty"`
	TablesAdded   []string `json:"tables_added,omitempty"`
	TablesRemoved []string `json:"tables_removed,omitempty"`
}

// dataMapChanges compares the data maps of two normalised manifests service by service.
func dataMapChanges(old *Manifest, next Manifest) []DataMapChange {
	mapsOf := func(m *Manifest) map[string]*datamap.Map {
		if m == nil || m.Data == nil {
			return nil
		}
		return m.Data.Services
	}
	before, after := mapsOf(old), mapsOf(&next)
	names := slices.Collect(maps.Keys(before))
	for n := range after {
		if _, ok := before[n]; !ok {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	var out []DataMapChange
	for _, n := range names {
		b, a := before[n], after[n]
		c := DataMapChange{Service: n}
		tables := map[string]int{}
		if b != nil {
			c.OldHash, c.OldBy = b.Hash(), b.Delete.By
			for _, t := range b.Tables {
				tables[t.Name]--
			}
		}
		if a != nil {
			c.NewHash, c.NewBy = a.Hash(), a.Delete.By
			for _, t := range a.Tables {
				tables[t.Name]++
			}
		}
		switch {
		case c.OldHash == c.NewHash:
			continue
		case b == nil:
			c.Action = "added"
		case a == nil:
			c.Action = "removed"
		default:
			c.Action = "changed"
		}
		for _, t := range slices.Sorted(maps.Keys(tables)) {
			switch tables[t] {
			case 1:
				c.TablesAdded = append(c.TablesAdded, t)
			case -1:
				c.TablesRemoved = append(c.TablesRemoved, t)
			}
		}
		out = append(out, c)
	}
	return out
}

// RoleChange is what an apply does to one of the app's roles.
type RoleChange struct {
	Name string `json:"name"`
	// Action is added, changed or removed; kept means the manifest says otherwise, but the role was created or edited
	// in Matura, so it stays as it is.
	Action string `json:"action"`
	// Permissions are the role's after the apply (before it, for a removed role).
	Permissions []string `json:"permissions"`
}

// generic is a manifest as plain JSON values, so that two compare by what they say: the free-form sections come back
// from the database with their keys in another order than they were sent in.
func generic(m Manifest) (map[string]any, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	return out, dec.Decode(&out)
}

// sameManifest says whether two normalized manifests say the same.
func sameManifest(a, b Manifest) bool {
	x, errx := generic(a)
	y, erry := generic(b)
	return errx == nil && erry == nil && reflect.DeepEqual(x, y)
}

// manifestChanges lists how next differs from old; every setting of next is an addition when old is nil.
func manifestChanges(old *Manifest, next Manifest) ([]ManifestChange, error) {
	before := map[string]any{}
	if old != nil {
		var err error
		if before, err = generic(*old); err != nil {
			return nil, err
		}
	}
	after, err := generic(next)
	if err != nil {
		return nil, err
	}
	out := []ManifestChange{}
	diffObjects(&out, "", before, after)
	for i := range out {
		out[i].Effect = effectOf(out[i].Path)
	}
	// one line per data map that changes, saying so: it changes what Matura deletes or checks
	for _, c := range dataMapChanges(old, next) {
		mc := ManifestChange{Path: "data.services." + c.Service, Action: c.Action, Effect: EffectDeletion}
		if c.OldHash != "" {
			mc.Before = map[string]any{"hash": c.OldHash, "delete_by": c.OldBy}
		}
		if c.NewHash != "" {
			mc.After = map[string]any{"hash": c.NewHash, "delete_by": c.NewBy, "tables_added": c.TablesAdded,
				"tables_removed": c.TablesRemoved}
		}
		out = append(out, mc)
	}
	// and one line per data map whose person marks change: it changes what erasing a person removes
	out = append(out, erasureChanges(old, next)...)
	return out, nil
}

// erasureOf is what a map says about erasing a person: the people block and the marked tables with their marks.
func erasureOf(m *datamap.Map) (string, []string) {
	if m == nil || !m.HasPerson() {
		return "", nil
	}
	var tables []string
	marks := map[string]any{}
	for _, t := range m.Tables {
		if t.Person != nil {
			tables = append(tables, t.Name)
			marks[t.Name] = t.Person
		}
	}
	for _, s := range m.Shared {
		if s.Person != nil {
			tables = append(tables, s.Name)
			marks[s.Name] = s.Person
		}
	}
	raw, _ := json.Marshal(map[string]any{"people": m.People, "marks": marks})
	return string(raw), tables
}

// erasureChanges compares the person marks of two normalised manifests' data maps, service by service.
func erasureChanges(old *Manifest, next Manifest) []ManifestChange {
	mapsOf := func(m *Manifest) map[string]*datamap.Map {
		if m == nil || m.Data == nil {
			return nil
		}
		return m.Data.Services
	}
	before, after := mapsOf(old), mapsOf(&next)
	names := slices.Collect(maps.Keys(before))
	for n := range after {
		if _, ok := before[n]; !ok {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	var out []ManifestChange
	for _, n := range names {
		b, bt := erasureOf(before[n])
		a, at := erasureOf(after[n])
		if a == b {
			continue
		}
		mc := ManifestChange{Path: "data.services." + n + ".person", Action: "changed", Effect: EffectErasure}
		switch {
		case b == "":
			mc.Action = "added"
		case a == "":
			mc.Action = "removed"
		}
		if b != "" {
			mc.Before = map[string]any{"tables": bt}
		}
		if a != "" {
			mc.After = map[string]any{"tables": at}
		}
		out = append(out, mc)
	}
	return out
}

func diffObjects(out *[]ManifestChange, prefix string, before, after map[string]any) {
	keys := slices.Collect(maps.Keys(before))
	for k := range after {
		if _, ok := before[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		diffValues(out, prefix+k, before[k], after[k])
	}
}

// diffValues compares one setting; null and an absent key are the same nothing.
func diffValues(out *[]ManifestChange, path string, before, after any) {
	switch {
	case reflect.DeepEqual(before, after):
		return
	case before == nil:
		if m, ok := after.(map[string]any); ok && len(m) > 0 {
			diffObjects(out, path+".", map[string]any{}, m)
		} else if names, entries, ok := named(after); ok {
			for _, n := range names {
				*out = append(*out, ManifestChange{Path: path + "." + n, Action: "added", After: entries[n]})
			}
		} else {
			*out = append(*out, ManifestChange{Path: path, Action: "added", After: after})
		}
		return
	case after == nil:
		*out = append(*out, ManifestChange{Path: path, Action: "removed", Before: before})
		return
	}
	if b, ok := before.(map[string]any); ok {
		if a, ok := after.(map[string]any); ok {
			diffObjects(out, path+".", b, a)
			return
		}
	}
	bn, b, bok := named(before)
	an, a, aok := named(after)
	if bok && aok {
		n := len(*out)
		for _, name := range bn {
			if _, ok := a[name]; !ok {
				*out = append(*out, ManifestChange{Path: path + "." + name, Action: "removed", Before: b[name]})
			}
		}
		for _, name := range an {
			if was, ok := b[name]; !ok {
				*out = append(*out, ManifestChange{Path: path + "." + name, Action: "added", After: a[name]})
			} else {
				diffValues(out, path+"."+name, was, a[name])
			}
		}
		if len(*out) == n { // the same entries in another order
			*out = append(*out, ManifestChange{Path: path, Action: "changed", Before: bn, After: an})
		}
		return
	}
	*out = append(*out, ManifestChange{Path: path, Action: "changed", Before: before, After: after})
}

// named reads a list of objects that each have their own "name": the names in order, and the entries by name.
func named(v any) ([]string, map[string]any, bool) {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil, nil, false
	}
	names := make([]string, 0, len(list))
	entries := make(map[string]any, len(list))
	for _, item := range list {
		m, _ := item.(map[string]any)
		name, _ := m["name"].(string)
		if _, seen := entries[name]; name == "" || seen {
			return nil, nil, false
		}
		names = append(names, name)
		entries[name] = item
	}
	return names, entries, true
}

// roleChanges compares the app's roles before and after an apply, and names those the manifest could not change.
func roleChanges(before, after []Role, defined []RoleDef) []RoleChange {
	was := map[string]Role{}
	for _, r := range before {
		was[r.Name] = r
	}
	is := map[string]Role{}
	out := []RoleChange{}
	for _, r := range after {
		is[r.Name] = r
		old, ok := was[r.Name]
		switch {
		case !ok:
			out = append(out, RoleChange{Name: r.Name, Action: "added", Permissions: r.Permissions})
		case !slices.Equal(old.Permissions, r.Permissions) || !eqPtr(old.Description, r.Description) ||
			old.IsDefault != r.IsDefault:
			out = append(out, RoleChange{Name: r.Name, Action: "changed", Permissions: r.Permissions})
		}
	}
	for _, r := range before {
		if _, ok := is[r.Name]; !ok {
			out = append(out, RoleChange{Name: r.Name, Action: "removed", Permissions: r.Permissions})
		}
	}
	for _, def := range defined {
		r, ok := is[def.Name]
		if ok && (r.Origin == "platform" || r.Edited) && (!slices.Equal(r.Permissions, normalizePerms(def.Permissions)) ||
			(def.Description != "" && (r.Description == nil || *r.Description != def.Description))) &&
			!slices.ContainsFunc(out, func(c RoleChange) bool { return c.Name == def.Name }) {
			out = append(out, RoleChange{Name: r.Name, Action: "kept", Permissions: r.Permissions})
		}
	}
	return out
}
