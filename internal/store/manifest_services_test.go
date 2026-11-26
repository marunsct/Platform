// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/store"
)

func TestManifestServices(t *testing.T) {
	parse := func(storage string) (store.Manifest, error) {
		var m store.Manifest
		raw := `{"slug":"notes","auth":{},"roles":[{"name":"user","permissions":["a.b"]}],"default_role":"user"` +
			storage + `}`
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		return m, m.Normalize()
	}
	names := func(m store.Manifest) string {
		var out []string
		for _, s := range m.StorageServices() {
			out = append(out, s.Name+":"+strings.Join(s.Modes, "+")+":"+s.Default+":"+s.Manager)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct{ name, in, want string }{
		{"nothing said", ``, "main:shared:shared:app"},
		{"tenancy only", `,"tenancy":{"modes":["schema"],"managers":["platform"]}`, "main:schema:schema:platform"},
		{"tenancy and another service", `,"tenancy":{"modes":["schema"]},"services":[{"name":"logs","kind":"postgres"}]`,
			"main:schema:schema:app logs:shared:shared:app"},
		{"main as a service", `,"tenancy":{"workspace_scoped":true},"services":[{"name":"main","kind":"postgres",
			"modes":["shared","database"],"default":"database","manager":"platform","extensions":["vector"]}]`,
			"main:shared+database:database:platform"},
		{"no main", `,"services":[{"name":"logs","kind":"postgres","manager":"platform"}]`, "logs:shared:shared:platform"},
		{"a cache", `,"services":[{"name":"cache","kind":"valkey","modes":["shared","tenant"],"manager":"platform"}]`,
			"cache:shared+tenant:shared:platform"},
		{"celery over a queue and the main database", `,"tenancy":{"modes":["shared"]},"services":[
			{"name":"jobs","kind":"celery","broker":"queue","results":"queue","database":"main"},
			{"name":"queue","kind":"valkey","manager":"platform"}]`, "main:shared:shared:app queue:shared:shared:platform"},
		{"a cache of the app's own", `,"services":[{"name":"cache","kind":"valkey"}]`, "cache:shared:shared:app"},
	} {
		m, err := parse(c.in)
		if err != nil || names(m) != c.want {
			t.Errorf("%s: %q %v, want %q", c.name, names(m), err, c.want)
			continue
		}
		// what maturad stores can be applied again, and says the same
		stored, _ := json.Marshal(m)
		var again store.Manifest
		if err := json.Unmarshal(stored, &again); err != nil {
			t.Fatal(err)
		}
		if err := again.Normalize(); err != nil {
			t.Errorf("%s: applying the stored manifest again: %v", c.name, err)
		}
		if twice, _ := json.Marshal(again); string(twice) != string(stored) {
			t.Errorf("%s: applying again changed it:\n%s\n%s", c.name, twice, stored)
		}
		// older replicas and the contract read "main" from tenancy
		if strings.HasPrefix(c.want, "main:") && len(m.Tenancy.Modes) == 0 {
			t.Errorf("%s: tenancy is empty", c.name)
		}
	}
	for _, c := range []struct{ in, want string }{
		{`,"tenancy":{"modes":["schema"]},"services":[{"name":"main","kind":"postgres"}]`, "same storage"},
		{`,"services":[{"name":"main","kind":"valkey"}]`, "Postgres storage"},
		{`,"services":[{"name":"cache","kind":"valkey","modes":["schema"]}]`, "one of shared, tenant"},
		{`,"services":[{"name":"cache","kind":"valkey","extensions":["vector"]}]`, "postgres service"},
		{`,"services":[{"name":"cache","kind":"valkey","default":"tenant"}]`, "default"},
		{`,"services":[{"name":"jobs","kind":"celery"}]`, "names its broker"},
		{`,"services":[{"name":"jobs","kind":"celery","broker":"cache"}]`, "not a valkey service"},
		{`,"services":[{"name":"logs","kind":"postgres","manager":"platform"},
			{"name":"jobs","kind":"celery","broker":"logs"}]`, "not a valkey service"},
		{`,"services":[{"name":"q","kind":"valkey","modes":["tenant"],"manager":"platform"},
			{"name":"jobs","kind":"celery","broker":"q"}]`, "mode shared"},
		{`,"services":[{"name":"q","kind":"valkey"},{"name":"jobs","kind":"celery","broker":"q"}]`, "manager platform"},
		{`,"services":[{"name":"q","kind":"valkey","manager":"platform"},{"name":"r","kind":"valkey"},
			{"name":"jobs","kind":"celery","broker":"q","results":"r"}]`, "the results \"r\" needs the manager"},
		{`,"services":[{"name":"q","kind":"valkey","manager":"platform"},
			{"name":"jobs","kind":"celery","broker":"q","database":"main"}]`, "not a postgres service"},
		{`,"services":[{"name":"q","kind":"valkey","manager":"platform"},
			{"name":"jobs","kind":"celery","broker":"q","modes":["shared"]}]`, "belong to the services it names"},
		{`,"services":[{"name":"main","kind":"celery","broker":"q"}]`, "Postgres storage"},
		{`,"services":[{"name":"q","kind":"mysql"}]`, "not a kind"},
		{`,"services":[{"name":"Main","kind":"postgres"}]`, "service name"},
		{`,"services":[{"name":"a_b","kind":"postgres"}]`, "service name"},
		{`,"services":[{"name":"a","kind":"postgres"},{"name":"a","kind":"postgres"}]`, "twice"},
		{`,"services":[{"name":"a","kind":"postgres","modes":["tenant"]}]`, `service "a": mode`},
		{`,"services":[{"name":"a","kind":"postgres","default":"schema"}]`, "default"},
		{`,"services":[{"name":"a","kind":"postgres","manager":"both"}]`, "manager"},
		{`,"services":[{"name":"a","kind":"postgres","broker":"x"}]`, "celery"},
	} {
		if _, err := parse(c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.in, err, c.want)
		}
	}
}
