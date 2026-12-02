// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/store"
)

func launchManifest(l store.Launch) store.Manifest {
	return store.Manifest{Slug: "notes", Name: "Notes", DefaultRole: "viewer",
		Auth:   store.ManifestAuth{RedirectURIs: []string{"https://notes.example.com/cb", "http://localhost:7000/*"}},
		Roles:  []store.RoleDef{{Name: "viewer", Permissions: []string{"note.read"}}},
		Launch: &l}
}

// TestLaunchRules: the launch block of a manifest (access features §3.2).
func TestLaunchRules(t *testing.T) {
	png := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("\x89PNG...."))
	good := []store.Launch{
		{URL: "https://notes.example.com/login?org={tenant}"},
		{URL: "https://NOTES.example.com/t/{tenant_id}/w/{workspace_id}", Description: "Take notes", Icon: png},
		{URL: "http://localhost:7000/login"},
		{Description: "No address yet"},
	}
	for _, l := range good {
		m := launchManifest(l)
		if err := m.Normalize(); err != nil {
			t.Errorf("%+v refused: %v", l, err)
		}
	}
	big := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", 33<<10)))
	bad := map[string]store.Launch{
		"another origin":       {URL: "https://evil.example.net/login"},
		"another port":         {URL: "https://notes.example.com:8443/login"},
		"http elsewhere":       {URL: "http://notes.example.com/cb"},
		"relative":             {URL: "/login"},
		"javascript":           {URL: "javascript:alert(1)"},
		"user name":            {URL: "https://ann@notes.example.com/login"},
		"fragment":             {URL: "https://notes.example.com/login#x"},
		"unknown placeholder":  {URL: "https://notes.example.com/login?u={user}"},
		"stray brace":          {URL: "https://notes.example.com/login?u={"},
		"placeholder in host":  {URL: "https://{tenant}.notes.example.com/login"},
		"too long":             {URL: "https://notes.example.com/" + strings.Repeat("a", 2000)},
		"long description":     {Description: strings.Repeat("d", 141)},
		"two lines":            {Description: "one\ntwo"},
		"icon from elsewhere":  {Icon: "https://notes.example.com/icon.png"},
		"icon of another type": {Icon: "data:text/html;base64," + base64.StdEncoding.EncodeToString([]byte("<b>"))},
		"icon not base64":      {Icon: "data:image/png,abc"},
		"icon too big":         {Icon: big},
	}
	for name, l := range bad {
		m := launchManifest(l)
		var inv *store.InvalidError
		if err := m.Normalize(); !errors.As(err, &inv) {
			t.Errorf("%s: %v", name, err)
		}
	}
	m := launchManifest(store.Launch{})
	if err := m.Normalize(); err != nil || m.Launch != nil {
		t.Fatalf("an empty launch block: %v %+v", err, m.Launch)
	}
}

func TestLaunchExpand(t *testing.T) {
	l := &store.Launch{URL: "https://a.example/{tenant}/x?t={tenant_id}&w={workspace_id}"}
	if got := l.Expand("ac me&x", "t1", ""); got != "https://a.example/ac%20me%26x/x?t=t1&w=" {
		t.Fatalf("expanded: %s", got)
	}
	var none *store.Launch
	if none.Expand("a", "b", "c") != "" || (&store.Launch{Description: "d"}).Expand("a", "b", "c") != "" {
		t.Fatal("an app without a launch url has no address")
	}
}
