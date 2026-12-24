// SPDX-License-Identifier: Apache-2.0

package store

import (
	"net/url"
	"slices"
	"strings"
)

// The integration profiles (ADR 0011): how much of Matura's contract an app takes on itself. They are the Levels 0 to
// 3 of contract §10. A manifest that says nothing has not declared one: Matura then guesses nothing and shows nothing.
const (
	ProfileGateway   = "gateway"   // Level 0: behind a gateway, which is not built (refuseNewGateway)
	ProfileOIDC      = "oidc"      // Level 1: a standard OIDC login that checks Matura's token
	ProfileDirectory = "directory" // Level 2: also keeps the contract tables current
	ProfilePlacement = "placement" // Level 3: also routes to storage made for each organisation
)

// Profiles lists the profiles, lowest level first.
var Profiles = []string{ProfileGateway, ProfileOIDC, ProfileDirectory, ProfilePlacement}

// Integration is the manifest's `integration` block (ADR 0011). It declares what the app does; it changes nothing that
// tenancy and services mean, and Matura does not turn it into a promise: the app's isolation level still rests on
// evidence (isolationlevel.go).
type Integration struct {
	// Profile is one of Profiles.
	Profile string `json:"profile"`
}

// Events is the manifest's `events` block (P3).
type Events struct {
	// WebhookURL is where maturad POSTs the app's events. Applying the manifest makes the endpoint, or changes its
	// address, and tells the signing secret once, in the response that made it. Leaving the address out later does not
	// delete the endpoint.
	WebhookURL string `json:"webhook_url,omitempty"`
}

// maxWebhookURL bounds an address in a manifest.
const maxWebhookURL = 2000

// normalizeIntegration validates the integration and events blocks. Both are read by older replicas too, which
// refuse unknown fields in a request; they never read the stored manifest strictly, so a stored one without them loads.
func (m *Manifest) normalizeIntegration() error {
	if i := m.Integration; i != nil {
		i.Profile = strings.TrimSpace(i.Profile)
		if !slices.Contains(Profiles, i.Profile) {
			return invalid("integration.profile %q must be one of %s", i.Profile, strings.Join(Profiles[1:], ", "))
		}
		if i.Profile == ProfilePlacement && !slices.ContainsFunc(m.StorageServices(), func(s Service) bool {
			return s.Kind == "postgres" && (slices.Contains(s.Modes, "schema") || slices.Contains(s.Modes, "database"))
		}) {
			return invalid("integration.profile placement needs a postgres service that can run in schema or database " +
				"mode: the profile says storage is made for each organisation")
		}
	}
	if e := m.Events; e != nil {
		e.WebhookURL = strings.TrimSpace(e.WebhookURL)
		if *e == (Events{}) {
			m.Events = nil
			return nil
		}
		if len(e.WebhookURL) > maxWebhookURL {
			return invalid("events.webhook_url is longer than %d characters", maxWebhookURL)
		}
		if err := validWebhookURL(e.WebhookURL, AllowHTTPWebhooks); err != nil {
			return invalid("events.webhook_url: %s", strings.TrimPrefix(err.Error(), "webhook url "))
		}
		if u, _ := url.Parse(e.WebhookURL); u.Fragment != "" {
			return invalid("events.webhook_url may not hold a fragment")
		}
	}
	return nil
}

// refuseNewGateway refuses a manifest that newly says the app is behind the gateway: there is none to be behind yet
// (ADR 0013). An app stored with the profile keeps it.
func refuseNewGateway(old *Manifest, m Manifest) error {
	is := func(m Manifest) bool { return m.Integration != nil && m.Integration.Profile == ProfileGateway }
	if !is(m) || old != nil && is(*old) {
		return nil
	}
	return invalid("integration.profile gateway: the gateway is not available in this release; use %s, or leave the "+
		"block out", strings.Join(Profiles[1:], ", "))
}

// WebhookURL is the address the manifest declares for the app's events; "" when it declares none.
func (m Manifest) WebhookURL() string {
	if m.Events == nil {
		return ""
	}
	return m.Events.WebhookURL
}

// IntegrationView is what people are shown about an app's declared profile, in plain words (docs/guide/integration-profiles.md).
// It states what the app declares and what Matura does for that profile; it never states more than the isolation
// level's evidence, which is shown beside it.
type IntegrationView struct {
	Profile string `json:"profile"`
	Label   string `json:"label"`
	// Line says what Matura guarantees for the profile.
	Line string `json:"line"`
	// Needs is what the app must do for the profile to hold.
	Needs string `json:"needs"`
	// DoorOnly is true for the profiles whose guarantee ends at who gets in: "protected at the door only", unless the
	// isolation level shows tested or separate storage.
	DoorOnly bool `json:"door_only"`
	// Caveat is the honest sentence about what the profile does not give.
	Caveat string `json:"caveat"`
}

// profileViews are the words of the profiles, from the plug-and-play review §5.4 and §6.
var profileViews = map[string]IntegrationView{
	ProfileGateway: {Label: "Gateway",
		Line:     "Matura does not check this; your own proxy must: that only signed-in members who hold a role in the app reach it.",
		Needs:    "The app must be reachable only through that proxy.",
		DoorOnly: true,
		Caveat:   "Protected at the door only: keeping organisations' records apart inside the app is the app's own work."},
	ProfileOIDC: {Label: "Standard sign-in",
		Line:     "The token names one organisation and the person's permissions in it.",
		Needs:    "The app must have a standard OIDC login and check the token.",
		DoorOnly: true,
		Caveat:   "Protected at the door only: keeping organisations' records apart inside the app is the app's own work."},
	ProfileDirectory: {Label: "Standard sign-in with a people directory",
		Line:     "People and removals arrive within seconds, and the change feed repairs gaps.",
		Needs:    "The app must also keep Matura's contract tables.",
		DoorOnly: true,
		Caveat:   "Protected at the door only: who is a member is kept in step, but keeping organisations' records apart inside the app is the app's own work."},
	ProfilePlacement: {Label: "Standard sign-in, directory and separate storage",
		Line:   "Matura makes storage that only that organisation's credentials reach.",
		Needs:  "The app must also route each organisation to its own storage.",
		Caveat: "What is shown as the isolation level is still what the evidence supports."},
}

// IntegrationView is the declared profile in words; nil when the manifest declares none.
func (m Manifest) IntegrationView() *IntegrationView {
	if m.Integration == nil {
		return nil
	}
	v, ok := profileViews[m.Integration.Profile]
	if !ok {
		return nil
	}
	v.Profile = m.Integration.Profile
	return &v
}
