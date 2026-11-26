// SPDX-License-Identifier: Apache-2.0

// Package version says which build of Matura a binary is. A release sets Version and Commit when it links:
//
//	go build -ldflags "-X github.com/marunsct/Platform/internal/version.Version=1.0.0 \
//	  -X github.com/marunsct/Platform/internal/version.Commit=<git commit>" ./cmd/maturad
//
// Without them the values Go records in the binary are used, so a plain build still says where it came from.
package version

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

// Set with -ldflags "-X …"; empty in a build that did not set them.
var (
	Version string // release version without the leading "v", for example "1.0.0"
	Commit  string // the commit the binary was built from
)

// Info is what a binary knows about its build.
type Info struct {
	Version string // "dev" when nothing says otherwise
	Commit  string // "unknown" when nothing says otherwise
}

// Get returns this binary's version and commit.
func Get() Info {
	bi, _ := debug.ReadBuildInfo()
	return resolve(Version, Commit, bi)
}

// resolve prefers the linked values, then the module version and VCS stamp in bi (which may be nil).
func resolve(version, commit string, bi *debug.BuildInfo) Info {
	if bi != nil {
		if v := bi.Main.Version; version == "" && v != "(devel)" {
			version = v
		}
		if commit == "" {
			var dirty bool
			for _, s := range bi.Settings {
				switch s.Key {
				case "vcs.revision":
					commit = s.Value
				case "vcs.modified":
					dirty = s.Value == "true"
				}
			}
			if commit != "" && dirty {
				commit += "+dirty"
			}
		}
	}
	version = strings.TrimPrefix(version, "v")
	if version == "" {
		version = "dev"
	}
	if commit == "" {
		commit = "unknown"
	}
	return Info{Version: version, Commit: commit}
}

// Line is what `<name> version` prints.
func Line(name string) string {
	i := Get()
	return fmt.Sprintf("%s %s (commit %s, %s, %s/%s)", name, i.Version, i.Commit, runtime.Version(), runtime.GOOS,
		runtime.GOARCH)
}
