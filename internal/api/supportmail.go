// SPDX-License-Identifier: Apache-2.0

package api

import (
	"fmt"
	"strings"
	"time"

	"github.com/marunsct/Platform/internal/store"
)

// supportRequestTTL is how long a request waits for an owner before it lapses (the store reads it as expired).
const supportRequestTTL = 24 * time.Hour

// composeSupport writes the message a tenant's owners get when an operator asks for support access: without it a
// request waits unseen until it lapses.
func (s *Server) composeSupport(t store.Tenant, a store.SupportAccess) store.Email {
	// a name with a line break must not add header lines (the mailer would refuse the message)
	name := strings.Join(strings.Fields(t.Name), " ")
	operator := "An operator"
	if a.OperatorEmail != nil && *a.OperatorEmail != "" {
		operator = *a.OperatorEmail + ", an operator"
	}
	link := strings.TrimRight(s.invites.PublicURL, "/") + "/portal/t/" + t.ID.String() + "/settings"
	at := func(when time.Time) string { return when.UTC().Format("2 January 2006 15:04 MST") }

	subject := "Support access requested for " + name
	text := fmt.Sprintf("%s of %s, asks for read-only access to the admin pages of %s (%s) for %s.", operator,
		s.invites.Product, name, t.Slug, spoken(a.DurationMinutes))
	next := "Nothing opens until an owner approves it. Approve or deny it here:\n" + link + "\n\n" +
		"The request lapses on " + at(a.RequestedAt.Add(supportRequestTTL)) + " if nobody answers."
	if a.AutoApproved && a.ExpiresAt != nil {
		subject = "Support access started for " + name
		text = fmt.Sprintf("%s of %s, has read-only access to the admin pages of %s (%s) for %s, until %s. The "+
			"organisation allows support access without approval.", operator, s.invites.Product, name, t.Slug,
			spoken(a.DurationMinutes), at(*a.ExpiresAt))
		next = "To end it early, revoke it here (the same page changes the setting):\n" + link
	}
	if t.Status != "active" {
		// members, owners included, cannot use a tenant that is not active; the operator's reason stays with operators
		next += "\n\nThe organisation is " + strings.ReplaceAll(t.Status, "_", " ") + ", so this cannot be answered " +
			"in the portal until it is active again."
	}
	return store.Email{Subject: subject, Body: "Hello,\n\n" + text + "\n\nReason: " + a.Reason + "\n\n" + next + "\n"}
}

// spoken writes a number of minutes as people say it: "1 hour 30 minutes".
func spoken(minutes int) string {
	var parts []string
	for _, u := range []struct {
		n    int
		name string
	}{{minutes / 60, "hour"}, {minutes % 60, "minute"}} {
		switch u.n {
		case 0:
		case 1:
			parts = append(parts, "1 "+u.name)
		default:
			parts = append(parts, fmt.Sprintf("%d %ss", u.n, u.name))
		}
	}
	return strings.Join(parts, " ")
}
