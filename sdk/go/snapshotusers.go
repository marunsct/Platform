// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// SnapshotUsersCap is the most users one call of the snapshot endpoint names.
const SnapshotUsersCap = 100

// SnapshotUsers returns the user rows, as a snapshot carries them, of those of these users who are members of the
// tenant, in calls of at most SnapshotUsersCap ids. Users who are not members are left out. A maturad that does not know
// the call yet answers with the whole snapshot, which is then read a page at a time when it is large.
func (c *Client) SnapshotUsers(ctx context.Context, app, tenant string, users []string) ([]json.RawMessage, error) {
	missing := map[string]bool{}
	for _, u := range users {
		missing[strings.ToLower(u)] = true
	}
	var out []json.RawMessage
	take := func(s *Snapshot) error {
		var t struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(s.Tenant, &t) != nil || !strings.EqualFold(t.ID, tenant) {
			return fmt.Errorf("%w: maturad answered with another tenant's users when asked for %s", ErrNotRouted, tenant)
		}
		for _, row := range s.Users {
			var u struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(row, &u) == nil && missing[strings.ToLower(u.ID)] {
				delete(missing, strings.ToLower(u.ID))
				out = append(out, row)
			}
		}
		return nil
	}
	for len(users) > 0 {
		n := min(len(users), SnapshotUsersCap)
		var s Snapshot
		err := c.do(ctx, http.MethodGet, "/v1/apps/"+seg(app)+"/snapshot",
			url.Values{"tenant": {tenant}, "users": {strings.Join(users[:n], ",")}}, nil, &s, false)
		var api *APIError
		if errors.As(err, &api) && api.Problem == "too-many-rows" {
			done := errors.New("found them all")
			err = c.SnapshotPages(ctx, app, tenant, 0, func(p *Snapshot) error {
				if err := take(p); err != nil || len(missing) > 0 {
					return err
				}
				return done
			})
			if err != nil && !errors.Is(err, done) {
				return nil, err
			}
			return out, nil
		}
		if err == nil {
			err = take(&s)
		}
		if err != nil {
			return nil, err
		}
		users = users[n:]
	}
	return out, nil
}
