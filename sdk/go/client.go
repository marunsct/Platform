// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrCursorExpired: the stored cursor is older than the feed keeps (30 days); take a snapshot (Sync.Bootstrap).
var ErrCursorExpired = errors.New("matura: change-feed cursor expired")

// Client calls maturad's app endpoints with the app's client id and secret (HTTP Basic): the change feed, snapshots
// and data placement. MyTenants alone is called with a user's token. An error answer is an *APIError; calls that are
// safe to repeat are made again after 429, 502, 503, 504 and failed connections (MaxRetries, WithoutRetry).
type Client struct {
	BaseURL      string // maturad, e.g. https://id.example.com
	ClientID     string
	ClientSecret string
	HTTPClient   *http.Client // default: a client with a 10s timeout
	// MaxRetries is how often a call that is safe to repeat is made again (default 3; negative: never).
	MaxRetries int
}

// defaultHTTPClient serves clients made without an HTTPClient.
var defaultHTTPClient = &http.Client{Timeout: 10 * time.Second}

// NewClient returns a client for maturad at baseURL.
func NewClient(baseURL, clientID, clientSecret string) *Client {
	return &Client{BaseURL: baseURL, ClientID: clientID, ClientSecret: clientSecret,
		HTTPClient: &http.Client{Timeout: 10 * time.Second}}
}

// do makes one call with the app's credentials. A POST carries an Idempotency-Key made for it.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any, gone bool) error {
	return c.send(ctx, c.basic, call{method: method, path: path, query: query, body: body, gone: gone}, out)
}

// post makes a POST that may be repeated as it is, without an Idempotency-Key: it only reads, or repeating it is
// harmless.
func (c *Client) post(ctx context.Context, path string, body, out any) error {
	return c.send(ctx, c.basic, call{method: http.MethodPost, path: path, body: body, safe: true}, out)
}

func (c *Client) basic(r *http.Request) { r.SetBasicAuth(c.ClientID, c.ClientSecret) }

// call is one call to maturad.
type call struct {
	method, path string
	query        url.Values
	body         any
	gone         bool   // 410 is an expired cursor
	safe         bool   // a POST that may be repeated without an Idempotency-Key
	key          string // the Idempotency-Key of a POST, when it is not one made for each call
}

// send makes a call with the credentials authorize puts on the request, again when that is safe (apierror.go).
func (c *Client) send(ctx context.Context, authorize func(*http.Request), r call, out any) error {
	u := strings.TrimRight(c.BaseURL, "/") + r.path
	if len(r.query) > 0 {
		u += "?" + r.query.Encode()
	}
	var body []byte
	if r.body != nil {
		var err error
		if body, err = json.Marshal(r.body); err != nil {
			return err
		}
	}
	key := r.key
	if key == "" && r.method == http.MethodPost && !r.safe {
		key = idempotencyKey()
	}
	retries, waited := c.retries(ctx), time.Duration(0)
	for made := 0; ; made++ {
		status, header, raw, err := c.attempt(ctx, authorize, r.method, u, key, body)
		var failure error
		switch {
		case err != nil:
			if ctx.Err() != nil || !brokenConnection(err) {
				return err
			}
			failure, header = err, nil
		case status < 300:
			if out == nil || len(raw) == 0 {
				return nil
			}
			return json.Unmarshal(raw, out)
		default:
			api := newAPIError(status, header, raw, time.Now())
			if status == http.StatusGone && r.gone {
				return fmt.Errorf("%w: %s", ErrCursorExpired, api.Detail)
			}
			if !retryable(api, key != "") {
				return api
			}
			failure = api
		}
		d := pause(header, made)
		if made >= retries || d > maxRetryWait-waited || !wait(ctx, d) {
			return failure
		}
		waited += d
	}
}

// attempt makes one request and reads its answer.
func (c *Client) attempt(ctx context.Context, authorize func(*http.Request), method, u, key string,
	body []byte) (int, http.Header, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, nil, err
	}
	authorize(req)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = defaultHTTPClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	// one byte more than the most, so that an answer that does not fit is an error, not a cut one
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return 0, nil, nil, err
	}
	if len(raw) > MaxResponseBytes {
		return 0, nil, nil, fmt.Errorf("%w: %s %s answered more than %d bytes", ErrResponseTooLarge, method, req.URL.Path,
			MaxResponseBytes)
	}
	return resp.StatusCode, resp.Header, raw, nil
}

// MaxResponseBytes is the largest answer the client reads.
const MaxResponseBytes = 64 << 20

// ErrResponseTooLarge: an answer was larger than MaxResponseBytes. A snapshot read a page at a time
// (Client.SnapshotPages) never is.
var ErrResponseTooLarge = errors.New("matura: the answer is too large")

func seg(s string) string { return url.PathEscape(s) }

// ChangesPage is one page of the change feed.
type ChangesPage struct {
	Items      []*Event `json:"items"`
	NextCursor string   `json:"next_cursor"`
	HasMore    bool     `json:"has_more"`
}

// Changes returns the changes after cursor (an opaque value from NextCursor; "" for the start), in commit order. An
// expired cursor returns an error wrapping ErrCursorExpired. limit 0 means 500.
func (c *Client) Changes(ctx context.Context, app, cursor string, limit int) (*ChangesPage, error) {
	if limit <= 0 {
		limit = 500
	}
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var page ChangesPage
	if err := c.do(ctx, http.MethodGet, "/v1/apps/"+seg(app)+"/changes", q, nil, &page, true); err != nil {
		return nil, err
	}
	return &page, nil
}

// Cursor is an opaque change-feed position; maturad may send it as a number or a string.
type Cursor string

func (c *Cursor) UnmarshalJSON(b []byte) error {
	var v any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return err
	}
	if v == nil {
		*c = ""
	} else {
		*c = Cursor(fmt.Sprint(v))
	}
	return nil
}

// Snapshot is a page of the current state, for bootstrap (contract §7). Without a tenant it is the index: Cursor,
// Roles, the Tenants that have the app enabled and those that left (TenantsLeft); with a tenant, that tenant's
// directory and placement. NextPage says that more of it follows (Client.SnapshotPages reads them all).
type Snapshot struct {
	Cursor Cursor `json:"cursor"`
	// AsOfVersion is the newest version handed out when the page began: a role or tenant the app holds with a version
	// up to it that the whole index does not name was deleted, or left (Contract.Reconcile in maturapg).
	AsOfVersion int64             `json:"as_of_version"`
	Tenant      json.RawMessage   `json:"tenant,omitempty"`
	Workspaces  []json.RawMessage `json:"workspaces,omitempty"`
	Users       []json.RawMessage `json:"users,omitempty"`
	Memberships []json.RawMessage `json:"memberships,omitempty"`
	Grants      []json.RawMessage `json:"grants,omitempty"`
	Placement   json.RawMessage   `json:"placement,omitempty"`
	Roles       []json.RawMessage `json:"roles,omitempty"`
	Tenants     []string          `json:"tenants,omitempty"`
	TenantsLeft []TenantLeft      `json:"tenants_left,omitempty"`
	// AppStatus is, with a tenant, the tenant's switch for the app: "disabled" answers the tenant's row only.
	AppStatus string `json:"app_status,omitempty"`
	NextPage  string `json:"next_page,omitempty"`
}

// TenantLeft is a tenant that had the app and turned it off, or is being or was deleted: its row as it is now, and the
// app's switch for it with that switch's version.
type TenantLeft struct {
	Tenant     json.RawMessage `json:"tenant"`
	AppStatus  string          `json:"app_status"`
	AppVersion int64           `json:"app_version"`
}

// DefaultSnapshotPage is the page size SnapshotPages asks for when given none.
const DefaultSnapshotPage = 1000

// Snapshot returns the index (tenant "") or one tenant's state in one answer. Above 5,000 rows maturad refuses that
// with an *APIError whose Problem is "too-many-rows": read it with SnapshotPages.
func (c *Client) Snapshot(ctx context.Context, app, tenant string) (*Snapshot, error) {
	return c.SnapshotPage(ctx, app, tenant, "", 0)
}

// SnapshotPage returns one page of a snapshot: at most limit rows (0: the whole snapshot in one answer) after page,
// the NextPage of the page before ("" for the first).
func (c *Client) SnapshotPage(ctx context.Context, app, tenant, page string, limit int) (*Snapshot, error) {
	q := url.Values{}
	if tenant != "" {
		q.Set("tenant", tenant)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if page != "" {
		q.Set("page", page)
	}
	var s Snapshot
	if err := c.do(ctx, http.MethodGet, "/v1/apps/"+seg(app)+"/snapshot", q, nil, &s, false); err != nil {
		return nil, err
	}
	return &s, nil
}

// SnapshotPages reads a snapshot to its end, limit rows a page (0: DefaultSnapshotPage), and gives each page to fn as
// it comes: apply each in a transaction of its own. Continue the change feed from the first page's Cursor. An error
// from fn stops the reading and is returned.
func (c *Client) SnapshotPages(ctx context.Context, app, tenant string, limit int, fn func(*Snapshot) error) error {
	if limit <= 0 {
		limit = DefaultSnapshotPage
	}
	page := ""
	for {
		s, err := c.SnapshotPage(ctx, app, tenant, page, limit)
		if err != nil {
			return err
		}
		if err := fn(s); err != nil {
			return err
		}
		if s.NextPage == "" {
			return nil
		}
		if s.NextPage == page {
			return fmt.Errorf("matura: the snapshot of %q does not move on from page %q", tenant, page)
		}
		page = s.NextPage
	}
}

// SnapshotIndex is the whole index of a snapshot, its pages read and put together.
type SnapshotIndex struct {
	Cursor      Cursor // the first page's: continue the change feed from here
	AsOfVersion int64  // the first page's
	Roles       []json.RawMessage
	Tenants     []string
	TenantsLeft []TenantLeft
}

// Index reads the whole index (the snapshot without a tenant), limit rows a page (0: DefaultSnapshotPage).
func (c *Client) Index(ctx context.Context, app string, limit int) (*SnapshotIndex, error) {
	var out *SnapshotIndex
	err := c.SnapshotPages(ctx, app, "", limit, func(s *Snapshot) error {
		if out == nil {
			out = &SnapshotIndex{Cursor: s.Cursor, AsOfVersion: s.AsOfVersion, Roles: s.Roles}
		}
		out.Tenants = append(out.Tenants, s.Tenants...)
		out.TenantsLeft = append(out.TenantsLeft, s.TenantsLeft...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Placement is where a tenant's data lives for the app (technical specification §7).
type Placement struct {
	ID            string `json:"id"`
	TenantID      string `json:"tenant_id"`
	AppID         string `json:"app_id"`
	Mode          string `json:"mode"`    // shared, schema or database
	Manager       string `json:"manager"` // platform or app
	DBServerID    string `json:"db_server_id,omitempty"`
	DatabaseName  string `json:"database_name,omitempty"`
	SchemaName    string `json:"schema_name,omitempty"`
	LocationLabel string `json:"location_label,omitempty"`
	State         string `json:"state"` // requested, provisioned, ready, moving, retiring, deleted
	Error         string `json:"error,omitempty"`
	Version       int64  `json:"version"`
}

// Credentials connect to platform-managed storage. Keep them in memory only and ask again after ExpiresAt.
type Credentials struct {
	Host       string    `json:"host"`
	Port       int       `json:"port"`
	SSLMode    string    `json:"sslmode"`
	Database   string    `json:"database"`
	User       string    `json:"user"`
	Password   string    `json:"password"`
	SearchPath string    `json:"search_path,omitempty"`
	Mode       string    `json:"mode"`
	ExpiresAt  time.Time `json:"expires_at"`
	// ConnectionLimit is how many connections the tenant's own role may have open in all (its plan's limit); 0: no limit.
	ConnectionLimit int `json:"connection_limit,omitempty"`
}

// StorageRegistration is storage the app created itself (placement manager "app").
type StorageRegistration struct {
	LocationLabel string `json:"location_label"`
	DatabaseName  string `json:"database_name,omitempty"`
	SchemaName    string `json:"schema_name,omitempty"`
}

// Credential purposes: Runtime for serving requests, Migrate for the role that owns the tables.
const (
	PurposeRuntime = "runtime"
	PurposeMigrate = "migrate"
)

func placementPath(app, tenant string) string {
	return "/v1/apps/" + seg(app) + "/placements/" + seg(tenant)
}

func (c *Client) placementCall(ctx context.Context, method, path string, body any) (*Placement, error) {
	var p Placement
	if err := c.do(ctx, method, path, nil, body, &p, false); err != nil {
		return nil, err
	}
	return &p, nil
}

// Placement returns where the tenant's data lives: mode, manager and state.
func (c *Client) Placement(ctx context.Context, app, tenant string) (*Placement, error) {
	return c.placementCall(ctx, http.MethodGet, placementPath(app, tenant), nil)
}

// RegisterPlacement records storage the app created itself; the placement becomes provisioned.
func (c *Client) RegisterPlacement(ctx context.Context, app, tenant string, s StorageRegistration) (*Placement, error) {
	return c.placementCall(ctx, http.MethodPut, placementPath(app, tenant), s)
}

// Credentials returns a connection for platform-managed storage. PurposeMigrate returns the role that owns the tables
// (different from the runtime role in shared mode).
func (c *Client) Credentials(ctx context.Context, app, tenant, purpose string) (*Credentials, error) {
	if purpose == "" {
		purpose = PurposeRuntime
	}
	var cr Credentials
	err := c.post(ctx, placementPath(app, tenant)+"/credentials", map[string]string{"purpose": purpose}, &cr)
	if err != nil {
		return nil, err
	}
	return &cr, nil
}

// PlacementReady tells Matura the app migrated the tenant's storage and serves it.
func (c *Client) PlacementReady(ctx context.Context, app, tenant string) (*Placement, error) {
	return c.placementCall(ctx, http.MethodPost, placementPath(app, tenant)+":ready", nil)
}

// PlacementDeleted tells Matura the app deleted a retiring tenant's data; Matura then drops platform-managed storage.
func (c *Client) PlacementDeleted(ctx context.Context, app, tenant string) (*Placement, error) {
	return c.placementCall(ctx, http.MethodPost, placementPath(app, tenant)+":deleted", nil)
}

// PlacementDeletedWithReport is PlacementDeleted with the app's own account of what it deleted (see DeletionReport).
func (c *Client) PlacementDeletedWithReport(ctx context.Context, app, tenant string, report DeletionReport) (*Placement,
	error) {
	return c.placementCall(ctx, http.MethodPost, placementPath(app, tenant)+":deleted",
		struct {
			Report DeletionReport `json:"report"`
		}{report})
}
