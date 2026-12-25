// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/marunsct/Platform/internal/conformance/evidence"
)

// KitVersion is the version of the kit's checks. It goes up when a check or probe is added, changed or removed, so that
// evidence says which checks a pass covers.
const KitVersion = "1.4.0"

// Evidence is what the kit posts to POST /admin/v1/evidence: the result as evidence of kind app-conformance.
type Evidence struct {
	Kind    string           `json:"kind"`
	Passed  bool             `json:"passed"`
	Details evidence.Details `json:"details"`
}

// Evidence turns a run into evidence. build is what the operator names as the build of the app tested (a version or an
// image digest), and may be empty. The evidence holds the check ids and their statuses and nothing the app answered.
func (r Report) Evidence(m *Manifest, build string, at time.Time) Evidence {
	d := evidence.Details{App: m.Slug, ManifestHash: m.Hash, RegisteredHash: m.RegisteredHash, KitVersion: KitVersion, Build: build, Time: at.UTC().Truncate(time.Second),
		Coverage: map[string]evidence.Count{}}
	for _, c := range r.Checks {
		status, n := c.Status, d.Coverage[c.Group]
		switch status {
		case Skip:
			status, d.Skipped, n.Skipped = "skipped", d.Skipped+1, n.Skipped+1
		case Fail:
			d.Failed, n.Failed = d.Failed+1, n.Failed+1
		default:
			status, d.Passed, n.Passed = "pass", d.Passed+1, n.Passed+1
		}
		d.Coverage[c.Group] = n
		d.Checks = append(d.Checks, evidence.Check{ID: c.ID, Status: status})
	}
	return Evidence{Kind: evidence.Kind, Passed: d.Failed == 0, Details: d}
}

// PostEvidence sends ev to the maturad at baseURL with an operator token that has the scope app-conformance:<slug>. It returns the
// id of the evidence recorded.
func PostEvidence(ctx context.Context, client *http.Client, baseURL, token string, ev Evidence) (int64, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	body, err := json.Marshal(ev)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/admin/v1/evidence", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		var p struct {
			Detail string `json:"detail"`
			Title  string `json:"title"`
		}
		_ = json.Unmarshal(raw, &p)
		why := p.Detail
		if why == "" {
			why = p.Title
		}
		return 0, fmt.Errorf("maturad answered %d: %s", resp.StatusCode, strings.TrimSpace(why))
	}
	var out struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.ID, nil
}
