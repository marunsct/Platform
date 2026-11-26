// SPDX-License-Identifier: Apache-2.0

package version

import (
	"runtime/debug"
	"strings"
	"testing"
)

func TestResolve(t *testing.T) {
	stamped := &debug.BuildInfo{Main: debug.Module{Version: "v1.2.3"}, Settings: []debug.BuildSetting{
		{Key: "vcs.revision", Value: "abc123"}, {Key: "vcs.modified", Value: "true"}}}
	for name, c := range map[string]struct {
		version, commit string
		bi              *debug.BuildInfo
		want            Info
	}{
		"linked values win":       {"1.0.0", "f00", stamped, Info{"1.0.0", "f00"}},
		"a leading v is dropped":  {"v1.0.0-rc.1", "f00", nil, Info{"1.0.0-rc.1", "f00"}},
		"from the build info":     {"", "", stamped, Info{"1.2.3", "abc123+dirty"}},
		"a development build":     {"", "", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, Info{"dev", "unknown"}},
		"nothing recorded at all": {"", "", nil, Info{"dev", "unknown"}},
	} {
		if got := resolve(c.version, c.commit, c.bi); got != c.want {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
}

func TestLine(t *testing.T) {
	defer func(v, c string) { Version, Commit = v, c }(Version, Commit)
	Version, Commit = "1.0.0", "f00"
	if got := Line("maturad"); !strings.HasPrefix(got, "maturad 1.0.0 (commit f00, go") {
		t.Errorf("got %q", got)
	}
}
