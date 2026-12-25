// SPDX-License-Identifier: Apache-2.0

package readiness

import (
	"fmt"
	"time"
)

// Trust is the public view of a report for the trust page: only controls marked public, their status and their
// framework references. No evidence text, tenant names or counts leave the installation; of what each organisation
// chooses for itself, the page gives the percentage that chose it.
type Trust struct {
	Product         string         `json:"product"`
	GeneratedAt     time.Time      `json:"generated_at"`
	Notice          string         `json:"notice"`
	InPlace         int            `json:"in_place"` // of the controls the installation answers for
	Applicable      int            `json:"applicable"`
	Available       int            `json:"available"` // controls each organisation chooses for itself
	SecurityContact string         `json:"security_contact,omitempty"`
	Region          string         `json:"region,omitempty"` // where the installation runs, in the operator's words
	Controls        []TrustControl `json:"controls"`
}

type TrustControl struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"` // in-place, not-in-place, available (organisations choose), not-applicable
	// Detail and SharePercent (rounded down) say how many organisations chose what is available
	Detail       string `json:"detail,omitempty"`
	SharePercent *int   `json:"share_percent,omitempty"`
	Refs         []Ref  `json:"refs"`
}

// Public builds the trust page's view of a report.
func Public(r Report, contact string) Trust {
	t := Trust{Product: r.Product, GeneratedAt: r.GeneratedAt, Notice: Notice, SecurityContact: contact,
		Region: r.Summary.Region, Controls: []TrustControl{}}
	for _, c := range r.Controls {
		if !c.Public {
			continue
		}
		out := TrustControl{ID: c.ID, Title: c.Title, Status: "not-applicable", Refs: c.Refs}
		switch {
		case c.Status == NotApplicable:
		case c.Kind == CustomerChoice:
			out.Status = "available"
			share := sharePercent(*c.Passing, *c.Total)
			out.SharePercent, out.Detail = &share, shareText(shareOf(c.ID), *c.Passing, *c.Total)
			t.Available++
		case c.Status == Pass:
			out.Status = "in-place"
			t.InPlace++
			t.Applicable++
		default:
			out.Status = "not-in-place"
			t.Applicable++
		}
		t.Controls = append(t.Controls, out)
	}
	return t
}

func shareText(format string, part, whole int) string {
	return fmt.Sprintf(format, percent(part, whole))
}

// shareOf is the catalogue's sentence for a customer-choice control.
func shareOf(id string) string {
	for _, c := range Catalogue {
		if c.ID == id && c.share != "" {
			return c.share
		}
	}
	return "chosen by %s of organisations"
}
