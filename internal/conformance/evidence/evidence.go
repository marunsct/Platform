// SPDX-License-Identifier: Apache-2.0

// Package evidence is the record a run of the conformance kit leaves in Matura: the details of `app-conformance`
// evidence (POST /admin/v1/evidence, ADR 0012 §8), how they are validated, and how long they count. It holds no data of
// the app or of its organisations: the manifest's hash, the kit's version and the check ids with whether each passed.
package evidence

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Kind is the evidence kind of a kit run. maturad accepts it in POST /admin/v1/evidence and lists it in GET.
const Kind = "app-conformance"

// MaxAge is how long a kit result counts for an app's isolation level (isolation audit §5.4): after that it is out of
// date and the level falls back. The portal's levels use Current.
const MaxAge = 30 * 24 * time.Hour

// MaxDetails is the size limit of the details of this kind: a long list of checks does not fit the 16 KiB of the others.
const MaxDetails = 128 << 10

// Current says whether a kit result recorded at recordedAt still counts at now.
func Current(recordedAt, now time.Time) bool {
	return !recordedAt.After(now.Add(time.Minute)) && now.Sub(recordedAt) <= MaxAge
}

// Stale is the opposite of Current.
func Stale(recordedAt, now time.Time) bool { return !Current(recordedAt, now) }

// Count is how the checks of one group ended.
type Count struct {
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
}

// LevelKitVersion is the first kit whose runs count for an app's isolation level: from it on, the kit lists what it had
// no endpoint for as skipped checks.
const LevelKitVersion = "1.3.0"

// VersionAtLeast says whether v is a release version (major.minor.patch) of min or later. Anything else is not.
func VersionAtLeast(v, min string) bool {
	a, okA := parseVersion(v)
	b, okB := parseVersion(min)
	return okA && okB && slices.Compare(a, b) >= 0
}

func parseVersion(s string) ([]int, bool) {
	parts := strings.Split(s, ".")
	out := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 31)
		if err != nil {
			return nil, false
		}
		out[i] = int(n)
	}
	return out, len(parts) == 3
}

// Details is the body of the details of app-conformance evidence.
type Details struct {
	App          string `json:"app"`           // the app's slug
	ManifestHash string `json:"manifest_hash"` // sha256:<hex> of the manifest file the kit was given
	// RegisteredHash is the same kind of hash of that file after Matura's own reading of it (the form maturad stores).
	// It is what Matura compares with its own hash of the app's manifest (store.ManifestHash); a kit that does not send
	// it is compared by ManifestHash alone, which matches only a file that is already in the stored form.
	RegisteredHash string    `json:"registered_hash,omitempty"`
	KitVersion     string    `json:"kit_version"`
	Build          string    `json:"build,omitempty"` // the app version or image digest the operator names
	Time           time.Time `json:"time"`            // when the kit ran
	Checks         []Check   `json:"checks"`
	Passed         int       `json:"passed"`
	Failed         int       `json:"failed"`
	Skipped        int       `json:"skipped"`
	// Coverage counts the same checks by group (authentication, isolation, probes, ...), so that a reader sees what a
	// pass is about. A kit from before 1.3.0 does not send it.
	Coverage map[string]Count `json:"coverage,omitempty"`
}

// Check is one check or probe of a run.
type Check struct {
	ID     string `json:"id"`
	Status string `json:"status"` // pass, fail or skipped
}

var (
	appSlugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	hashRE    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	groupRE   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,49}$`)
	checkIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	versionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,31}$`)
	buildRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,199}$`)
)

// Parse checks the details of app-conformance evidence and returns them. passed is the evidence's own flag: it must say
// whether the run had no failed check. Unknown fields are refused, so that nothing else rides along.
func Parse(details json.RawMessage, passed bool, now time.Time) (Details, error) {
	var d Details
	if len(bytes.TrimSpace(details)) == 0 {
		return d, errors.New("details are required for app-conformance evidence")
	}
	dec := json.NewDecoder(bytes.NewReader(details))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, fmt.Errorf("details: %w", err)
	}
	switch {
	case !appSlugRE.MatchString(d.App):
		return d, errors.New("details.app must be an app slug")
	case !hashRE.MatchString(d.ManifestHash):
		return d, errors.New("details.manifest_hash must be sha256: and 64 hex digits")
	case d.RegisteredHash != "" && !hashRE.MatchString(d.RegisteredHash):
		return d, errors.New("details.registered_hash must be sha256: and 64 hex digits")
	case !versionRE.MatchString(d.KitVersion):
		return d, errors.New("details.kit_version is missing or not a version")
	case d.Build != "" && !buildRE.MatchString(d.Build):
		return d, errors.New("details.build must be a version or image digest of at most 200 characters")
	case d.Time.IsZero() || d.Time.After(now.Add(10*time.Minute)):
		return d, errors.New("details.time must be when the kit ran, not in the future")
	case len(d.Checks) == 0 || len(d.Checks) > 5000:
		return d, errors.New("details.checks must list 1 to 5000 checks")
	}
	seen := map[string]bool{}
	var pass, fail, skip int
	for _, c := range d.Checks {
		if !checkIDRE.MatchString(c.ID) {
			return d, fmt.Errorf("details.checks: %q is not a check id", c.ID)
		}
		if seen[c.ID] {
			return d, fmt.Errorf("details.checks: %q is listed twice", c.ID)
		}
		seen[c.ID] = true
		switch c.Status {
		case "pass":
			pass++
		case "fail":
			fail++
		case "skipped":
			skip++
		default:
			return d, fmt.Errorf("details.checks: status of %q must be pass, fail or skipped", c.ID)
		}
	}
	if d.Passed != pass || d.Failed != fail || d.Skipped != skip {
		return d, errors.New("details.passed, failed and skipped must count the checks")
	}
	if d.Coverage != nil {
		var sum Count
		for group, n := range d.Coverage {
			if !groupRE.MatchString(group) || n.Passed < 0 || n.Failed < 0 || n.Skipped < 0 {
				return d, fmt.Errorf("details.coverage: %q is not a group with its counts", group)
			}
			sum.Passed, sum.Failed, sum.Skipped = sum.Passed+n.Passed, sum.Failed+n.Failed, sum.Skipped+n.Skipped
		}
		if sum != (Count{Passed: pass, Failed: fail, Skipped: skip}) {
			return d, errors.New("details.coverage must count every check once")
		}
	}
	if passed != (fail == 0) {
		return d, errors.New("passed must be true exactly when no check failed")
	}
	return d, nil
}
