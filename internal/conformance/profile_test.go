// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestKitReportsTheDeclaredProfile(t *testing.T) {
	const base = `{"slug":"notes","conformance":{"resources":[{"name":"n","create":{"path":"/n"},"list":{"path":"/n"}}]}`
	m, err := ParseManifest([]byte(base + `,"integration":{"profile":"gateway"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.Profile() != "gateway" {
		t.Fatalf("profile %q", m.Profile())
	}
	plain, err := ParseManifest([]byte(base + `}`))
	if err != nil || plain.Profile() != "" {
		t.Fatalf("%v %q", err, plain.Profile())
	}

	rep := Report{App: "http://x", Profile: m.Profile(), OK: true}
	var out bytes.Buffer
	rep.WriteText(&out)
	if !strings.Contains(out.String(), "Declared integration profile: gateway.") || !strings.Contains(out.String(), "door only") {
		t.Fatalf("text: %q", out.String())
	}
	raw, _ := json.Marshal(rep)
	if !strings.Contains(string(raw), `"profile":"gateway"`) {
		t.Fatalf("json: %s", raw)
	}
	out.Reset()
	Report{OK: true}.WriteText(&out)
	raw, _ = json.Marshal(Report{OK: true})
	if strings.Contains(out.String(), "profile") || strings.Contains(string(raw), "profile") {
		t.Fatalf("a manifest without a profile reports one: %q %s", out.String(), raw)
	}
}
