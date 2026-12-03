// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// DataMap is the app's data map of one service as Matura holds it (ADR 0012): its hash, who deletes by it, whether an
// operator approved this hash, and the map itself.
type DataMap struct {
	Service  string          `json:"service"`
	Hash     string          `json:"hash"`
	DeleteBy string          `json:"delete_by"` // app, matura or agent
	Approved bool            `json:"approved"`
	Map      json.RawMessage `json:"map"`
}

// DataMaps returns the app's data maps, one per storage service that has one.
func (c *Client) DataMaps(ctx context.Context, app string) ([]DataMap, error) {
	var out struct {
		Services []DataMap `json:"services"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/apps/"+seg(app)+"/data", nil, nil, &out, false)
	return out.Services, err
}

// RetiringBindings returns the bindings of every tenant of the app that are retiring: storage whose data the app must
// delete (or its agent, `matura data agent`). Call it after a restart to find what events were missed.
func (c *Client) RetiringBindings(ctx context.Context, app string) ([]Binding, error) {
	var out struct {
		Items []Binding `json:"items"`
	}
	err := c.do(ctx, http.MethodGet, bindingsPath(app), url.Values{"state": {"retiring"}}, nil, &out, false)
	return out.Items, err
}
