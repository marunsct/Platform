// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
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
}

// ManifestChange is one difference between two manifests.
type ManifestChange struct {
	// Path names the setting, its parts joined by dots; an entry of a list of named things (permissions, roles,
	// services) is named by its name, as in roles.editor.permissions.
	Path   string `json:"path"`
	Action string `json:"action"` // added, changed or removed
	Before any    `json:"before,omitempty"`
	After  any    `json:"after,omitempty"`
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
	return out, nil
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
