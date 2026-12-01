// SPDX-License-Identifier: Apache-2.0

package access

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/store"
)

// collectionsLock is the advisory lock (store.TryLeader) of the replica that runs the CollectionsWorker.
const collectionsLock = 7351051

// CollectionsWorker runs, on the replica that holds its leader lock, the background work of role collections and of
// access only through roles (docs/review/2026-11-30-portals-roles-linking.md §2.3, §2.5): each organisation's one-time
// change to the new access model (store.ChangeAccessModel), and the grants of collection changes that reached more
// people than one request handles (store.ApplyRoleCollections). It does not need OpenFGA.
type CollectionsWorker struct {
	Store *store.Store
	Log   *slog.Logger
	// PublicURL is the installation's address, for the link in the owners' mail; empty: the mail has no link.
	PublicURL string
	// ProductName names the product in the mail; default "Matura".
	ProductName string
	Interval    time.Duration // between rounds; default 5 s
}

func (w *CollectionsWorker) log() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}

// Run loops until ctx ends, leading while it holds the lock.
func (w *CollectionsWorker) Run(ctx context.Context) {
	stats.Standing(stats.RoleCollections)
	for ctx.Err() == nil {
		lctx, release, ok, err := w.Store.TryLeader(ctx, collectionsLock)
		if err != nil && ctx.Err() == nil {
			w.log().Warn("role collections: leader check failed", "err", err)
		}
		if ok {
			done := stats.Leading(stats.RoleCollections)
			w.lead(lctx)
			done()
			release()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (w *CollectionsWorker) lead(ctx context.Context) {
	interval := w.Interval
	if interval == 0 {
		interval = 5 * time.Second
	}
	if n, err := w.Store.AccessChangesPending(ctx); err == nil && n > 0 {
		w.log().Info("access only through roles: changing organisations", "pending", n)
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		err := w.Round(ctx)
		if ctx.Err() == nil {
			stats.Round(stats.RoleCollections, err)
			if err != nil {
				w.log().Warn("role collections round failed", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Round changes up to 50 organisations to the new access model and applies the collections waiting for it. Tests
// call it directly.
func (w *CollectionsWorker) Round(ctx context.Context) error {
	changed, err := w.Store.ChangeAccessModel(ctx, w.Mail, 50)
	if changed > 0 {
		w.log().Info("access only through roles: organisations changed", "count", changed)
	}
	applied, aerr := w.Store.ApplyRoleCollections(ctx)
	if applied > 0 {
		w.log().Info("role collections applied", "count", applied)
	}
	if err != nil {
		return err
	}
	return aerr
}

// Mail is the owners' mail about the change (store.AccessMail).
func (w *CollectionsWorker) Mail(c store.AccessChange) store.Email {
	product := w.ProductName
	if product == "" {
		product = "Matura"
	}
	var b strings.Builder
	b.WriteString("How people get access to apps in " + c.TenantName + " has changed.\n\n")
	b.WriteString("1. Owners hold every app's full role, as before. Nobody else holds a role without being given it.\n")
	b.WriteString("2. Admins manage access as before, but their own access to apps is now a role given to them like " +
		"anyone else's.\n")
	b.WriteString("3. New members get only what their invitation, sign-up link, directory group or role collection " +
		"gives them. An app's default role is now only a suggestion.\n\n")
	b.WriteString("Nobody has lost access:\n")
	if c.AdminsGranted > 0 {
		b.WriteString("- " + plural(c.Admins, "admin was", "admins were") + " given their apps' full roles " +
			"explicitly (" + plural(c.AdminsGranted, "grant", "grants") + ").\n")
	}
	if c.InvitationsCompleted > 0 {
		b.WriteString("- " + plural(c.InvitationsCompleted, "pending invitation now names", "pending invitations now name") +
			" the roles it would have given.\n")
	}
	if c.Collection != nil {
		b.WriteString("- Because people join through single sign-on or your directory, the role collection \"" +
			c.CollectionName + "\" gives everyone who joins the default roles, as before. You can change it or " +
			"turn it off.\n")
	}
	if c.ToReview > 0 {
		b.WriteString("- " + plural(c.ToReview, "role was", "roles were") + " probably given automatically by the " +
			"earlier rule. They stay until you decide.\n")
	}
	b.WriteString("\nReview them, and revoke what you do not want, here:\n")
	if w.PublicURL != "" {
		b.WriteString(strings.TrimRight(w.PublicURL, "/") + "/portal/t/" + c.TenantID.String() + "/apps?review=defaults\n")
	} else {
		b.WriteString("the organisation's App access page in " + product + ".\n")
	}
	return store.Email{Subject: "How access to apps works in " + c.TenantName + " has changed", Body: b.String()}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
