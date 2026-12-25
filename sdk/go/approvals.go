// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

// A person's approval of what an agent wants to do (technical specification §20.6). The app asks with RequestApproval,
// the person answers in Matura's portal, and the app acts once, when Approved says so. Matura cannot stop an app that
// does not ask, and the approval is on record only when the app asked for it.

// ApprovalRequest asks one person whether an agent may do something.
type ApprovalRequest struct {
	ID         string `json:"id"`         // the app's own: letters, digits and . _ : -, at most 200
	Person     string `json:"person_id"`  // who is asked; they hold the permission themselves
	Agent      string `json:"agent_id"`   // the agent, which holds the permission too
	Permission string `json:"permission"` // one of the app's
	Summary    string `json:"summary"`    // what the agent wants to do, on one line of at most 200 characters
	// ExpiresIn is how many seconds there are for the answer and the use of it together: 60 to 86,400 (default 600).
	ExpiresIn int `json:"expires_in,omitempty"`
}

// The states of an Approval.
const (
	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalRefused  = "refused"
	ApprovalExpired  = "expired" // with DecidedAt: it was approved, and not used in time
	ApprovalUsed     = "used"
)

// Approval is a request and how it stands.
type Approval struct {
	ID         string     `json:"id"`
	State      string     `json:"state"`
	PersonID   string     `json:"person_id"`
	AgentID    string     `json:"agent_id"`
	Permission string     `json:"permission"`
	Summary    string     `json:"summary"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	DecidedAt  *time.Time `json:"decided_at"`
	UsedAt     *time.Time `json:"used_at"`
	URL        string     `json:"url"` // where the person answers
}

// approvalPoll is how often Approved asks for the answer.
var approvalPoll = 2 * time.Second

func approvalsPath(app, tenant string) string {
	return "/v1/apps/" + seg(app) + "/tenants/" + seg(tenant) + "/approvals"
}

// RequestApproval asks a person for an approval. The same request again answers it as it is now.
func (c *Client) RequestApproval(ctx context.Context, app, tenant string, r ApprovalRequest) (*Approval, error) {
	var out Approval
	if err := c.post(ctx, approvalsPath(app, tenant), r, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Approval returns how a request stands, by the app's id for it.
func (c *Client) Approval(ctx context.Context, app, tenant, id string) (*Approval, error) {
	var out Approval
	if err := c.do(ctx, http.MethodGet, approvalsPath(app, tenant)+"/"+seg(id), nil, nil, &out, false); err != nil {
		return nil, err
	}
	return &out, nil
}

// UseApproval uses an approval, which works once: act only when it returns no error. An *APIError whose Problem is
// "approval-not-usable" says that it is not approved, ran out, was used, or that the person or the agent no longer
// holds the permission.
func (c *Client) UseApproval(ctx context.Context, app, tenant, id string) (*Approval, error) {
	var out Approval
	if err := c.do(ctx, http.MethodPost, approvalsPath(app, tenant)+"/"+seg(id)+":use", nil, nil, &out, false); err != nil {
		return nil, err
	}
	return &out, nil
}

// Approved waits for the person's answer, asking every 2 seconds, and uses the approval. It returns true only when
// that succeeded: go on then, once. A refusal, a request that ran out and an approval that was used are false. It ends
// with ctx, whose error it returns; the request waits on then, and Approved may be called again. decided, unless nil,
// is closed or sent to when the app got matura.approval.decided for this request, and the answer is then looked up at
// once.
func (c *Client) Approved(ctx context.Context, app, tenant, id string, decided <-chan struct{}) (bool, error) {
	for {
		pause := approvalPoll
		a, err := c.Approval(ctx, app, tenant, id)
		var api *APIError
		var network net.Error
		switch {
		case ctx.Err() != nil:
			return false, ctx.Err()
		case errors.As(err, &api) && temporary(api):
			pause = max(pause, api.RetryAfter)
		case brokenConnection(err) || (errors.As(err, &network) && network.Timeout()): // maturad is away
		case err != nil:
			return false, err
		case a.State == ApprovalApproved:
			_, err := c.UseApproval(ctx, app, tenant, id)
			if errors.As(err, &api) && api.Status == http.StatusConflict && api.Problem == "approval-not-usable" {
				return false, nil
			}
			return err == nil, err
		case a.State != ApprovalPending:
			return false, nil
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		case <-decided:
			timer.Stop()
			decided = nil // a closed channel would not let the next round wait
		case <-timer.C:
		}
	}
}
