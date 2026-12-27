// SPDX-License-Identifier: Apache-2.0

// Package api is maturad's HTTP API (technical specification §5).
package api

import (
	"container/list"
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marunsct/Platform/internal/access"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/outbound"
	"github.com/marunsct/Platform/internal/portal"
	"github.com/marunsct/Platform/internal/ratelimit"
	"github.com/marunsct/Platform/internal/readiness"
	"github.com/marunsct/Platform/internal/reqinfo"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

type Server struct {
	store *store.Store
	auth  Authenticator
	keys  secrets.KeyManager
	log   *slog.Logger
	seen  seenCache // profiles lately written, so unchanged ones skip the database
	// jobsWake tells this replica's job runner that a job was queued here (jobs.go)
	jobsWake jobsWake

	denied *ratelimit.Limiter // how often a refusal is written to the audit log (auditDenied)
	// appAudit is how often one app may write into one organisation's audit log (appaudit.go)
	appAudit *ratelimit.Limiter
	// approvals is how often one app may ask for approvals in one organisation (approvals.go)
	approvals *ratelimit.Limiter
	// signInFailures is how often a failed sign-in Keycloak reports is written to the audit log, per account and, for
	// unknown accounts, per address and in all (signinevents.go)
	signInFailures *ratelimit.Limiter
	// agentRefusals is how often one agent's refused token requests are written to the audit log (agentactivity.go)
	agentRefusals *ratelimit.Limiter
	// delegatesLeftOut is how often the log says that a token could not name every agent (warnDelegatesLeftOut)
	delegatesLeftOut *ratelimit.Limiter
	requestTimeout   time.Duration // how long an ordinary request may take; 0: requestTimeout

	source         string      // CloudEvents source of this installation
	internalRoutes []route     // /internal/v1 routes for Keycloak (TS5)
	internalApart  bool        // they have a listener of their own (InternalHandler), and Handler leaves them out
	routes         []string    // patterns registered by the last Handler call, for Routes
	invites        Invitations // invitation links and accept page (TS6)
	deleteGrace    time.Duration
	operatorSignup bool // only operators create tenants (MATURA_TENANT_SIGNUP=operators)
	// usageRetention is how long usage counted per day is kept (usagehistory.go); 0: not known, nothing is left out
	usageRetention time.Duration
	// operatorServiceAccounts gives operator access to clients' service accounts that hold the operator role
	// (MATURA_OPERATOR_SERVICE_ACCOUNTS=on)
	operatorServiceAccounts bool
	// operatorWithoutSecondFactor gives operator access to sign-ins that show no second factor
	// (MATURA_OPERATOR_SECOND_FACTOR=off)
	operatorWithoutSecondFactor bool
	trustedProxies              []netip.Prefix
	policies                    sync.Map         // tenant id -> cachedPolicy, for the IP allow-list
	kc                          *keycloak.Client // admin API of the realm (TS12, TS13); nil: those endpoints answer 503
	issuer                      string           // public realm URL, for the SSO details shown to tenant admins
	resolver                    TXTResolver      // DNS for domain verification
	outbound                    outbound.Policy  // where tenant-supplied URLs may point (default: public addresses only)
	portal                      *portal.Portal
	directory                   UserDirectory     // identity provider accounts of erased users (TS17); nil skips
	install                     readiness.Install // this installation's configuration, for readiness (TS24)
	trust                       trustCache        // rendered trust page (TS25)
	access                      *access.Service   // OpenFGA (TS11); nil: permission endpoints answer 501
	resource                    string            // maturad's public URL as an OAuth protected resource (TS15)
	apiAudience                 string            // the token audience maturad's API accepts
	revocations                 revocationCache   // recent token revocations (§21)
	ring                        *secrets.Ring     // the key ring, when keys is one (key rotation, tenant keys)
	draining                    atomic.Bool       // shutting down: readiness fails
	outdated                    atomic.Bool       // a newer maturad's schema: readiness fails
	limits                      limits            // rate limits (§9.4); off until SetRateLimits
	dataLoginTests              loginTests        // the connection test of a data login, spaced per login (data.go)
	// postgresExtensions are the extensions app manifests may list
	postgresExtensions []string
	// social is what the social sign-in providers are (social.go, access features §2); the zero value has none on
	social socialState
	// signupConf is how organisations' sign-up links work (signup.go, access features §4); see signup()
	signupConf atomic.Pointer[signupState]
	// assistant is the in-product assistant (assistant.go); nil: it does not exist here (MATURA_ASSISTANT=off)
	assistant *assistantState
	// dispatchTo is the handler Handler built first, which the assistant's calls go through (assistant_dispatch.go)
	dispatchTo atomic.Pointer[handlerBox]
	// externalPortalsOff is MATURA_EXTERNAL_PORTALS=off: organisations may not connect a portal of their own
	// (portalsettings.go); the zero value allows it, the default
	externalPortalsOff bool
	// launchKeys are the keys launch tickets are signed with, as this replica last read them (launch.go)
	launchKeys launchKeyCache
	// levels are the isolation levels organisations are shown, held for a minute (levels.go)
	levels levelCache
	// auditChecks and auditExports are the audit chains being read whole for a request (auditgate.go)
	auditChecks, auditExports chainGate
}

// seenProfile remembers a profile already written; it is re-checked after a minute so a deactivated account stops
// working without waiting for its profile to change.
type seenProfile struct {
	profile store.UserProfile
	at      time.Time
}

// maxSeen bounds the profiles a replica remembers.
const maxSeen = 100_000

// seenCache holds the profiles written most lately, by user id, dropping the one written longest ago when full. A
// user it has dropped is written again on their next request, as after a minute. The zero value is ready.
type seenCache struct {
	mu    sync.Mutex
	max   int // 0: maxSeen
	byID  map[uuid.UUID]*list.Element
	order list.List // of seenEntry, the oldest first
}

type seenEntry struct {
	id      uuid.UUID
	profile seenProfile
}

func (c *seenCache) Load(id uuid.UUID) (seenProfile, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.byID[id]; e != nil {
		return e.Value.(seenEntry).profile, true
	}
	return seenProfile{}, false
}

func (c *seenCache) Store(id uuid.UUID, p seenProfile) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.byID[id]; e != nil {
		e.Value = seenEntry{id, p}
		c.order.MoveToBack(e)
		return
	}
	if c.byID == nil {
		c.byID = map[uuid.UUID]*list.Element{}
	}
	limit := c.max
	if limit == 0 {
		limit = maxSeen
	}
	for len(c.byID) >= limit {
		delete(c.byID, c.order.Remove(c.order.Front()).(seenEntry).id)
	}
	c.byID[id] = c.order.PushBack(seenEntry{id, p})
}

// Delete forgets a user, whose next request then reads their status again.
func (c *seenCache) Delete(id uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.byID[id]; e != nil {
		c.order.Remove(e)
		delete(c.byID, id)
	}
}

func New(st *store.Store, auth Authenticator, keys secrets.KeyManager, log *slog.Logger) *Server {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	log = slog.New(reqinfo.LogHandler(log.Handler()))
	// with a key ring, keys can be rewrapped and checked whether or not tenant keys are on
	ring, _ := keys.(*secrets.Ring)
	return &Server{store: st, auth: auth, keys: keys, ring: ring, log: log, source: "matura://installation/main",
		deleteGrace: 30 * 24 * time.Hour, install: readiness.Install{Product: "Matura"},
		denied:         ratelimit.New(ratelimit.Limit{Rate: deniedRate, Burst: deniedBurst}),
		appAudit:       ratelimit.New(ratelimit.Limit{Rate: appAuditRate, Burst: appAuditBurst}),
		approvals:      ratelimit.New(ratelimit.Limit{Rate: approvalRate, Burst: approvalBurst}),
		signInFailures: ratelimit.New(ratelimit.Limit{Rate: signInFailureRate, Burst: signInFailureBurst}),
		agentRefusals:  ratelimit.New(ratelimit.Limit{Rate: agentRefusalRate, Burst: agentRefusalBurst}),

		delegatesLeftOut: ratelimit.New(perHour(1))}
}

// SetPostgresExtensions sets the extensions an app's manifest may list (MATURA_POSTGRES_EXTENSIONS); none by default.
func (s *Server) SetPostgresExtensions(names []string) { s.postgresExtensions = names }

// SetDeletionGrace sets how long a deleted tenant can be restored before the purger deletes it (default 30 days).
func (s *Server) SetDeletionGrace(d time.Duration) {
	if d >= 0 {
		s.deleteGrace = d
	}
}

// SetTenantSignup says who may create tenants: "operators" keeps it to operators; otherwise (the default) any
// signed-in person may.
func (s *Server) SetTenantSignup(who string) { s.operatorSignup = who == "operators" }

// AllowOperatorServiceAccounts gives operator access to a client's service account that holds the operator role
// (MATURA_OPERATOR_SERVICE_ACCOUNTS=on); by default it is refused, since its secret alone signs it in.
func (s *Server) AllowOperatorServiceAccounts(allow bool) { s.operatorServiceAccounts = allow }

// RequireOperatorSecondFactor says whether operator access takes proof of a second factor
// (MATURA_OPERATOR_SECOND_FACTOR); it does unless this turns it off.
func (s *Server) RequireOperatorSecondFactor(required bool) {
	s.operatorWithoutSecondFactor = !required
}

// SetSelfSignup configures organisations' sign-up links (MATURA_SELF_SIGNUP, MATURA_SIGNUP_*); by default they are
// allowed, with at most 1000 uses each, and people who joined only by them do not create organisations.
func (s *Server) SetSelfSignup(c SelfSignup) { s.signupConf.Store(newSignupState(c)) }

// operatorSecondFactor is MATURA_OPERATOR_SECOND_FACTOR as it applies: required or off.
func (s *Server) operatorSecondFactor() string {
	if s.operatorWithoutSecondFactor {
		return "off"
	}
	return "required"
}

// tenantSignup is the setting as the API reports it.
func (s *Server) tenantSignup() string {
	if s.operatorSignup {
		return "operators"
	}
	return "open"
}

// SetOutbound says which private targets URLs supplied by tenants may point at (MATURA_OUTBOUND_ALLOW).
func (s *Server) SetOutbound(p outbound.Policy) { s.outbound = p }

// SetSource sets the CloudEvents source this installation puts on events.
func (s *Server) SetSource(src string) {
	if src != "" {
		s.source = src
	}
}

// SetPortal configures the customer portal served at /portal/ (TS8).
func (s *Server) SetPortal(c portal.Config) {
	if c.Social == nil {
		c.Social = s.socialProviders // the social sign-in providers that are on (social.go)
	}
	s.portal = portal.New(c)
}

func (s *Server) Handler() http.Handler {
	s.routes = nil
	if s.portal == nil {
		s.portal = portal.New(portal.Config{})
	}
	mux := http.NewServeMux()
	s.handle(mux, "GET /healthz/live", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	s.handle(mux, "GET /healthz/ready", s.ready)
	// whoever types the bare address wants to sign in
	s.handle(mux, "GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/portal/", http.StatusFound) })
	s.handle(mux, "GET /invitations/accept", s.acceptPageHandler)
	s.handle(mux, "GET /agents/consent", s.consentPageHandler)
	s.handle(mux, "GET /invitations/preview", s.limitPublic(s.previewInvitation))
	s.handle(mux, "GET /v1/sso/discover", s.limitPublic(s.discoverSSO))  // public: home-realm discovery for sign-in pages
	s.handle(mux, "GET /signup/preview", s.limitPublic(s.previewSignup)) // public: the code is the credential
	s.handle(mux, "GET /v1/launch", s.limitPublic(s.launch))             // public: the signed ticket is the proof (launch.go)
	s.handle(mux, "GET /portal/config.json", s.portal.ConfigJSON)
	s.handle(mux, "GET /portal/", s.portal.Files)
	s.handle(mux, "GET /o/{slug}", s.organisationPortal)                   // portalapi.go: a short address of an organisation's portal
	s.handle(mux, "OPTIONS /v1/portal/", s.limitPublic(s.portalPreflight)) // cors.go: a preflight carries no token
	s.handle(mux, "GET /trust", s.limitPublic(s.trustPage(false)))
	s.handle(mux, "GET /trust.json", s.limitPublic(s.trustPage(true)))
	s.handle(mux, "GET /.well-known/oauth-protected-resource", s.protectedResource)
	// SCIM 2.0 per tenant, authenticated with the tenant's SCIM tokens (TS14)
	s.handle(mux, "GET /scim/v2/tenants/{tid}/ServiceProviderConfig", s.scim(s.scimServiceProviderConfig))
	s.handle(mux, "GET /scim/v2/tenants/{tid}/ResourceTypes", s.scim(s.scimResourceTypes))
	s.handle(mux, "GET /scim/v2/tenants/{tid}/Schemas", s.scim(s.scimSchemas))
	s.handle(mux, "GET /scim/v2/tenants/{tid}/ResourceTypes/{id}", s.scim(s.scimGetResourceType))
	s.handle(mux, "GET /scim/v2/tenants/{tid}/Schemas/{id}", s.scim(s.scimGetSchema))
	s.handle(mux, "GET /scim/v2/tenants/{tid}/Users", s.scim(s.scimListUsers))
	s.handle(mux, "POST /scim/v2/tenants/{tid}/Users", s.scim(s.scimCreateUser))
	s.handle(mux, "GET /scim/v2/tenants/{tid}/Users/{id}", s.scim(s.scimGetUser))
	s.handle(mux, "PUT /scim/v2/tenants/{tid}/Users/{id}", s.scim(s.scimReplaceUser))
	s.handle(mux, "PATCH /scim/v2/tenants/{tid}/Users/{id}", s.scim(s.scimPatchUser))
	s.handle(mux, "DELETE /scim/v2/tenants/{tid}/Users/{id}", s.scim(s.scimDeleteUser))
	s.handle(mux, "GET /scim/v2/tenants/{tid}/Groups", s.scim(s.scimListGroups))
	s.handle(mux, "POST /scim/v2/tenants/{tid}/Groups", s.scim(s.scimCreateGroup))
	s.handle(mux, "GET /scim/v2/tenants/{tid}/Groups/{id}", s.scim(s.scimGetGroup))
	s.handle(mux, "PUT /scim/v2/tenants/{tid}/Groups/{id}", s.scim(s.scimReplaceGroup))
	s.handle(mux, "PATCH /scim/v2/tenants/{tid}/Groups/{id}", s.scim(s.scimPatchGroup))
	s.handle(mux, "DELETE /scim/v2/tenants/{tid}/Groups/{id}", s.scim(s.scimDeleteGroup))
	s.handle(mux, "POST /scim/v2/tenants/{tid}/Bulk", s.scim(s.scimBulk))

	api := http.NewServeMux()
	s.handle(api, "GET /v1/me", s.getMe)
	s.handle(api, "GET /v1/tenants", s.listTenants)
	s.handle(api, "POST /v1/tenants", personOnly(s.createTenant))
	s.handle(api, "GET /v1/tenants/{tid}", s.getTenant)
	s.handle(api, "PATCH /v1/tenants/{tid}", s.patchTenant)
	s.handle(api, "DELETE /v1/tenants/{tid}", s.deleteTenant)
	s.handle(api, "POST /v1/tenants/{tid}", s.tenantAction) // {tid}:restore
	s.handle(api, "GET /v1/tenants/{tid}/entitlements", s.getEntitlements)
	s.handle(api, "GET /v1/tenants/{tid}/usage", s.getUsageHistory)
	s.handle(api, "GET /v1/tenants/{tid}/support-access", s.listSupportAccess)
	s.handle(api, "POST /v1/tenants/{tid}/support-access/{id}", s.supportAccessDecision) // {id}:approve, :deny, :revoke
	s.handle(api, "GET /v1/tenants/{tid}/workspaces", s.listWorkspaces)
	s.handle(api, "POST /v1/tenants/{tid}/workspaces", s.createWorkspace)
	s.handle(api, "GET /v1/tenants/{tid}/workspaces/{wid}", s.getWorkspace)
	s.handle(api, "PATCH /v1/tenants/{tid}/workspaces/{wid}", s.patchWorkspace)
	s.handle(api, "GET /v1/tenants/{tid}/members", s.listMembers)
	s.handle(api, "POST /v1/tenants/{tid}/members", s.addMember)
	s.handle(api, "GET /v1/tenants/{tid}/members/{uid}", s.getMember)
	s.handle(api, "PATCH /v1/tenants/{tid}/members/{uid}", s.patchMember)
	s.handle(api, "DELETE /v1/tenants/{tid}/members/{uid}", s.removeMember)
	s.handle(api, "GET /v1/tenants/{tid}/launcher", s.launcher)
	// an organisation's portal (docs/review/2026-11-30-portals-roles-linking.md §1): portalsettings.go, portalapi.go
	s.handle(api, "GET /v1/tenants/{tid}/portal", s.getPortalSettings)
	s.handle(api, "PUT /v1/tenants/{tid}/portal", s.putPortalSettings)
	s.handle(api, "POST /v1/tenants/{tid}/portal:rotate-secret", s.rotatePortalSecret)
	s.handle(api, "DELETE /v1/tenants/{tid}/portal/external", s.disconnectExternalPortal)
	s.handle(api, "DELETE /admin/v1/tenants/{tid}/portal/external", s.adminDisconnectExternalPortal)
	s.handle(api, "GET /v1/portal/{org}", s.getPortal)
	s.handle(api, "GET /v1/portal/{org}/apps", s.listPortalApps)
	s.handle(api, "GET /v1/tenants/{tid}/signup-links", s.listSignupLinks)
	s.handle(api, "POST /v1/tenants/{tid}/signup-links", s.createSignupLink)
	s.handle(api, "DELETE /v1/tenants/{tid}/signup-links/{id}", s.revokeSignupLink)
	s.handle(api, "POST /v1/signup:join", personOnly(s.joinBySignupLink))
	s.handle(api, "GET /v1/tenants/{tid}/apps", s.listTenantApps)
	s.handle(api, "PUT /v1/tenants/{tid}/apps/{app}", s.enableApp)
	s.handle(api, "DELETE /v1/tenants/{tid}/apps/{app}", s.disableApp)
	s.handle(api, "GET /v1/tenants/{tid}/grants", s.listGrants)
	s.handle(api, "POST /v1/tenants/{tid}/grants", s.createGrant)
	s.handle(api, "DELETE /v1/tenants/{tid}/grants/{id}", s.revokeGrant)
	// role collections (docs/review/2026-11-30-portals-roles-linking.md §2): collections.go
	s.handle(api, "POST /v1/tenants/{tid}/grants:revoke", s.revokeGrants)
	s.handle(api, "POST /v1/tenants/{tid}/access:keep", s.keepTenantAccess)
	s.handle(api, "GET /v1/tenants/{tid}/role-collections", s.listRoleCollections)
	s.handle(api, "POST /v1/tenants/{tid}/role-collections", s.createRoleCollection)
	s.handle(api, "GET /v1/tenants/{tid}/role-collections/{id}", s.getRoleCollection)
	s.handle(api, "PATCH /v1/tenants/{tid}/role-collections/{id}", s.patchRoleCollection)
	s.handle(api, "DELETE /v1/tenants/{tid}/role-collections/{id}", s.deleteRoleCollection)
	s.handle(api, "GET /v1/tenants/{tid}/role-collections/{id}/assignments", s.listCollectionAssignments)
	s.handle(api, "POST /v1/tenants/{tid}/role-collections/{id}/assignments", s.assignRoleCollection)
	s.handle(api, "POST /v1/tenants/{tid}/role-collections/{id}/assignments:bulk", s.assignRoleCollectionMany)
	s.handle(api, "DELETE /v1/tenants/{tid}/role-collections/{id}/assignments/{aid}", s.unassignRoleCollection)
	s.handle(api, "GET /v1/tenants/{tid}/members/{uid}/access", s.getMemberAccess)
	s.handle(api, "GET /v1/tenants/{tid}/agents", s.listAgents)
	s.handle(api, "POST /v1/tenants/{tid}/agents", s.createAgent)
	s.handle(api, "GET /v1/tenants/{tid}/agents/{id}", s.getAgent)
	s.handle(api, "PATCH /v1/tenants/{tid}/agents/{id}", s.patchAgent)
	s.handle(api, "DELETE /v1/tenants/{tid}/agents/{id}", s.deleteAgent)
	s.handle(api, "POST /v1/tenants/{tid}/agents/{id}", s.agentAction) // {id}:rotate-secret
	s.handle(api, "GET /v1/tenants/{tid}/placements", s.listPlacements)
	s.handle(api, "GET /v1/tenants/{tid}/bindings", s.listTenantBindings)
	s.handle(api, "GET /v1/tenants/{tid}/invitations", s.listInvitations)
	s.handle(api, "POST /v1/tenants/{tid}/invitations", s.createInvitation)
	s.handle(api, "POST /v1/tenants/{tid}/invitations:bulk", s.bulkInvitations)
	s.handle(api, "POST /v1/tenants/{tid}/invitations/{id}", s.invitationAction) // {id}:resend
	s.handle(api, "DELETE /v1/tenants/{tid}/invitations/{id}", s.revokeInvitation)
	s.handle(api, "POST /v1/invitations:accept", personOnly(s.acceptInvitation))
	s.handle(api, "GET /v1/tenants/{tid}/audit", s.listAudit)
	s.handle(api, "GET /v1/tenants/{tid}/audit/export", s.exportAudit)
	s.handle(api, "GET /v1/tenants/{tid}/audit:verify", s.verifyAudit)
	s.handle(api, "GET /v1/tenants/{tid}/audit/sinks", s.listAuditSinks)
	s.handle(api, "POST /v1/tenants/{tid}/audit/sinks", s.createAuditSink)
	s.handle(api, "PATCH /v1/tenants/{tid}/audit/sinks/{id}", s.patchAuditSink)
	s.handle(api, "DELETE /v1/tenants/{tid}/audit/sinks/{id}", s.deleteAuditSink)
	s.handle(api, "GET /v1/tenants/{tid}/security-policy", s.getSecurityPolicy)
	s.handle(api, "PUT /v1/tenants/{tid}/security-policy", s.putSecurityPolicy)
	s.handle(api, "GET /admin/v1/audit", s.adminListAudit)
	s.handle(api, "GET /admin/v1/audit:verify", s.adminVerifyAudit)
	s.handle(api, "GET /admin/v1/audit/export", s.exportInstallationAudit)        // installationsinks.go
	s.handle(api, "GET /admin/v1/audit/sinks", s.listInstallationSinks)           // installationsinks.go
	s.handle(api, "POST /admin/v1/audit/sinks", s.createInstallationSink)         // installationsinks.go
	s.handle(api, "PATCH /admin/v1/audit/sinks/{id}", s.patchInstallationSink)    // installationsinks.go
	s.handle(api, "DELETE /admin/v1/audit/sinks/{id}", s.deleteInstallationSink)  // installationsinks.go
	s.handle(api, "GET /admin/v1/operator-tokens", s.listOperatorTokens)          // operatortokens.go
	s.handle(api, "POST /admin/v1/operator-tokens", s.createOperatorToken)        // operatortokens.go
	s.handle(api, "DELETE /admin/v1/operator-tokens/{id}", s.revokeOperatorToken) // operatortokens.go
	s.handle(api, "GET /v1/apps", s.listApps)
	s.handle(api, "PUT /admin/v1/apps/{slug}", s.applyApp)
	s.handle(api, "GET /v1/apps/{slug}/roles", s.listRoles)
	s.handle(api, "POST /admin/v1/apps/{slug}/roles", s.createRole)
	s.handle(api, "GET /admin/v1/apps/{slug}/roles/{name}", s.getRole)
	s.handle(api, "PATCH /admin/v1/apps/{slug}/roles/{name}", s.patchRole)
	s.handle(api, "DELETE /admin/v1/apps/{slug}/roles/{name}", s.deleteRole)
	s.handle(api, "GET /admin/v1/plans", s.listPlans)
	s.handle(api, "PUT /admin/v1/plans/{id}", s.putPlan)
	s.handle(api, "GET /admin/v1/db-servers", s.listDBServers)
	s.handle(api, "POST /admin/v1/db-servers", s.createDBServer)
	s.handle(api, "PATCH /admin/v1/db-servers/{id}", s.patchDBServer)
	s.handle(api, "DELETE /admin/v1/db-servers/{id}", s.deleteDBServer)
	s.handle(api, "POST /admin/v1/db-servers/{id}/test", s.testDBServer)
	s.handle(api, "GET /admin/v1/service-instances", s.listInstances)
	s.handle(api, "POST /admin/v1/service-instances", s.createInstance)
	s.handle(api, "PATCH /admin/v1/service-instances/{id}", s.patchInstance)
	s.handle(api, "DELETE /admin/v1/service-instances/{id}", s.deleteInstance)
	s.handle(api, "POST /admin/v1/service-instances/{id}/test", s.testInstance)

	s.handle(api, "GET /v1/me/tenants", s.myTenants)
	s.handle(api, "POST /v1/me/tokens:revoke", s.revokeMyTokens)
	s.handle(api, "GET /v1/me/consent-request", s.consentRequest)
	s.handle(api, "GET /v1/me/consents", s.myConsents)
	s.handle(api, "POST /v1/me/consents", s.grantConsent)
	s.handle(api, "DELETE /v1/me/consents/{id}", s.withdrawMyConsent)
	s.handle(api, "GET /v1/me/api-keys", personOnly(s.myAPIKeys)) // API keys for scripts: apikeys.go
	s.handle(api, "POST /v1/me/api-keys", personOnly(s.createMyAPIKey))
	s.handle(api, "DELETE /v1/me/api-keys/{id}", personOnly(s.revokeMyAPIKey))
	s.handle(api, "GET /v1/tenants/{tid}/api-keys", s.listAPIKeys)
	s.handle(api, "GET /v1/tenants/{tid}/api-key-options", s.apiKeyOptions)
	s.handle(api, "DELETE /v1/tenants/{tid}/api-keys/{id}", s.revokeAPIKey)
	s.handle(api, "POST /v1/tenants/{tid}/agents/{id}/api-keys", s.createAgentAPIKey)
	s.handle(api, "GET /v1/me/approvals", personOnly(s.myApprovals))
	s.handle(api, "POST /v1/me/approvals/{id}", personOnly(s.decideApproval))   // {id}:approve, {id}:refuse
	s.handle(api, "GET /v1/me/client-consents", personOnly(s.myClientConsents)) // outside MCP clients: outsideclients.go
	s.handle(api, "DELETE /v1/me/client-consents/{id}", personOnly(s.withdrawMyClientConsent))
	s.handle(api, "GET /v1/tenants/{tid}/client-consents", s.clientConsents)
	s.handle(api, "DELETE /v1/tenants/{tid}/client-consents/{id}", s.withdrawClientConsent)
	s.handle(api, "GET /v1/tenants/{tid}/agents/{id}/consents", s.agentConsents)
	s.handle(api, "DELETE /v1/tenants/{tid}/agents/{id}/consents/{cid}", s.withdrawAgentConsent)
	s.handle(api, "GET /v1/tenants/{tid}/agents/{id}/oversight", s.agentDecisions) // agentactivity.go
	s.handle(api, "GET /v1/me/sessions", personOnly(s.mySessions))
	s.handle(api, "DELETE /v1/me/sessions", personOnly(s.signOutEverywhere))
	s.handle(api, "DELETE /v1/me/sessions/{id}", personOnly(s.deleteMySession))
	s.handle(api, "GET /v1/me/mfa", personOnly(s.myMFA))
	// sign-in methods (docs/review/2026-11-30-portals-roles-linking.md §3): identities.go
	s.handle(api, "GET /v1/me/identities", personOnly(s.listMyIdentities))
	s.handle(api, "POST /v1/me/identities:sync", personOnly(s.syncMyIdentities))
	s.handle(api, "DELETE /v1/me/identities/{alias}", personOnly(s.unlinkMyIdentity))
	s.handle(api, "GET /v1/tenants/{tid}/members/{uid}/sessions", s.memberSessions)
	s.handle(api, "POST /v1/tenants/{tid}/members/{uid}", s.memberAction) // {uid}:sign-out, {uid}:reset-mfa
	s.handle(api, "GET /v1/tenants/{tid}/sso", s.getSSO)
	s.handle(api, "GET /v1/tenants/{tid}/sso/setup", s.getSSOSetup)
	s.handle(api, "POST /v1/tenants/{tid}/sso", s.createSSO)
	s.handle(api, "PATCH /v1/tenants/{tid}/sso", s.updateSSO)
	s.handle(api, "DELETE /v1/tenants/{tid}/sso", s.deleteSSO)
	s.handle(api, "PUT /v1/tenants/{tid}/sso", s.replaceSSO)
	s.handle(api, "POST /v1/tenants/{tid}/sso:refresh", s.refreshSSO)
	s.handle(api, "GET /v1/tenants/{tid}/domains", s.listDomains)
	s.handle(api, "POST /v1/tenants/{tid}/domains", s.addDomain)
	s.handle(api, "POST /v1/tenants/{tid}/domains/{domain}", s.verifyDomain) // {domain}:verify
	s.handle(api, "DELETE /v1/tenants/{tid}/domains/{domain}", s.deleteDomain)
	s.handle(api, "GET /v1/tenants/{tid}/scim/tokens", s.listSCIMTokens)
	s.handle(api, "POST /v1/tenants/{tid}/scim/tokens", s.createSCIMToken)
	s.handle(api, "DELETE /v1/tenants/{tid}/scim/tokens/{id}", s.revokeSCIMToken)
	s.handle(api, "GET /v1/tenants/{tid}/scim/group-mappings", s.listSCIMGroupMappings)
	s.handle(api, "POST /v1/tenants/{tid}/scim/group-mappings", s.createSCIMGroupMapping)
	s.handle(api, "DELETE /v1/tenants/{tid}/scim/group-mappings/{id}", s.deleteSCIMGroupMapping)
	s.handle(api, "GET /v1/me/export", personOnly(s.exportMe))
	s.handle(api, "DELETE /v1/me", personOnly(s.deleteMe))
	s.handle(api, "GET /v1/tenants/{tid}/exports", s.listExports)
	s.handle(api, "POST /v1/tenants/{tid}/exports", s.createExport)
	s.handle(api, "GET /v1/tenants/{tid}/exports/{id}", s.getExport)
	s.handle(api, "GET /v1/tenants/{tid}/exports/{id}/download", s.downloadExport)
	s.handle(api, "GET /v1/tenants/{tid}/retention", s.getRetention)
	s.handle(api, "PUT /v1/tenants/{tid}/retention", s.putRetention)
	s.handle(api, "GET /admin/v1/users", s.listUsers)
	s.handle(api, "GET /admin/v1/users/{uid}", s.getUser)
	s.handle(api, "PATCH /admin/v1/users/{uid}", s.patchUser)
	s.handle(api, "DELETE /admin/v1/users/{uid}", s.deleteUser)
	s.handle(api, "POST /admin/v1/users/{uid}", s.userAction) // {uid}:revoke-tokens
	s.handle(api, "GET /admin/v1/keys", s.getKeys)
	s.handle(api, "POST /admin/v1/keys:rewrap", s.rewrapKeys)
	s.handle(api, "POST /admin/v1/users:import", s.importUsers)
	s.handle(api, "GET /admin/v1/jobs", s.listJobs)
	s.handle(api, "GET /admin/v1/jobs/{id}", s.getJob)
	s.handle(api, "GET /admin/v1/tenants/{tid}/billing", s.getBillingCustomer)
	s.handle(api, "PUT /admin/v1/tenants/{tid}/billing", s.putBillingCustomer)
	s.handle(api, "GET /admin/v1/billing/exports", s.billingExports)
	s.handle(api, "POST /admin/v1/billing/exports/{provider}", s.billingExportAction) // {provider}:rewind
	s.handle(api, "GET /admin/v1/billing/dead-letters", s.listDeadLetters)
	s.handle(api, "POST /admin/v1/billing/dead-letters:replay", s.replayDeadLetters)
	s.handle(api, "POST /admin/v1/billing/dead-letters/{id}", s.deadLetterAction) // {id}:replay
	s.handle(api, "GET /v1/tenants/{tid}/keys", s.getTenantKeys)
	s.handle(api, "GET /v1/tenants/{tid}/access-reviews", s.listAccessReviews)
	s.handle(api, "POST /v1/tenants/{tid}/access-reviews", s.startAccessReview)
	s.handle(api, "GET /v1/tenants/{tid}/access-reviews/{id}", s.getAccessReview)
	s.handle(api, "POST /v1/tenants/{tid}/access-reviews/{id}", s.accessReviewAction) // {id}:complete, :cancel
	s.handle(api, "GET /v1/tenants/{tid}/access-reviews/{id}/items", s.listAccessReviewItems)
	s.handle(api, "PATCH /v1/tenants/{tid}/access-reviews/{id}/items/{item}", s.decideAccessReviewItem)
	s.handle(api, "POST /v1/tenants/{tid}/keys:rotate", s.rotateTenantKey)
	s.handle(api, "PUT /v1/tenants/{tid}/keys/provider", s.putKeyProvider)
	s.handle(api, "DELETE /v1/tenants/{tid}/keys/provider", s.deleteKeyProvider)
	s.handle(api, "GET /admin/v1/apps/{slug}/secrets", s.listAppSecrets)
	s.handle(api, "POST /admin/v1/apps/{slug}/secrets", s.createAppSecret)
	s.handle(api, "DELETE /admin/v1/apps/{slug}/secrets/{id}", s.revokeAppSecret)
	s.handle(api, "GET /admin/v1/apps/{slug}/webhooks", s.listWebhooks)
	s.handle(api, "POST /admin/v1/apps/{slug}/webhooks", s.createWebhook)
	s.handle(api, "PATCH /admin/v1/apps/{slug}/webhooks/{id}", s.patchWebhook)
	s.handle(api, "DELETE /admin/v1/apps/{slug}/webhooks/{id}", s.deleteWebhook)
	s.handle(api, "POST /admin/v1/apps/{slug}/webhooks/{id}", s.webhookAction) // {id}:restart
	s.handle(api, "POST /admin/v1/apps/{slug}/webhooks/{id}/test", s.testWebhook)
	s.handle(api, "GET /admin/v1/tenants", s.adminListTenants)
	s.handle(api, "POST /admin/v1/tenants/{tid}", s.adminTenantAction) // {tid}:suspend, :resume, :restore
	s.handle(api, "DELETE /admin/v1/tenants/{tid}", s.adminDeleteTenant)
	s.handle(api, "PUT /admin/v1/tenants/{tid}/plan", s.putTenantPlan)
	s.handle(api, "GET /admin/v1/tenants/{tid}/owner-invitation", s.getOwnerInvitation)
	s.handle(api, "POST /admin/v1/tenants/{tid}/owner-invitation", s.sendOwnerInvitation)
	s.handle(api, "PUT /admin/v1/tenants/{tid}/apps/{app}/db-server", s.assignDBServer)
	s.handle(api, "PUT /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}/instance", s.assignInstance)
	s.handle(api, "POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}", s.adminBindingAction) // {service}:data-deleted
	s.handle(api, "GET /admin/v1/apps/{slug}/data", s.adminAppData)
	s.handle(api, "GET /admin/v1/apps/{slug}/data/{service}/grants", s.adminDataGrants)
	s.handle(api, "POST /admin/v1/apps/{slug}/data/{service}", s.adminDataAction) // {service}:approve
	s.handle(api, "PUT /admin/v1/apps/{slug}/data/{service}/logins/check", s.dataLogin(store.DataLoginCheck, s.putDataLogin))
	s.handle(api, "DELETE /admin/v1/apps/{slug}/data/{service}/logins/check", s.dataLogin(store.DataLoginCheck, s.deleteDataLogin))
	s.handle(api, "POST /admin/v1/apps/{slug}/data/{service}/logins/check/test", s.dataLogin(store.DataLoginCheck, s.testDataLogin))
	s.handle(api, "PUT /admin/v1/apps/{slug}/data/{service}/logins/export", s.dataLogin(store.DataLoginExport, s.putDataLogin))
	s.handle(api, "DELETE /admin/v1/apps/{slug}/data/{service}/logins/export", s.dataLogin(store.DataLoginExport, s.deleteDataLogin))
	s.handle(api, "POST /admin/v1/apps/{slug}/data/{service}/logins/export/test", s.dataLogin(store.DataLoginExport, s.testDataLogin))
	s.handle(api, "POST /admin/v1/tenants/{tid}/apps/{app}/data-export", s.adminDataExport)
	s.handle(api, "POST /v1/tenants/{tid}/apps/{app}/data-export", s.tenantDataExport)
	s.handle(api, "PUT /admin/v1/apps/{slug}/data/{service}/logins/delete", s.dataLogin(store.DataLoginDelete, s.putDataLogin))
	s.handle(api, "DELETE /admin/v1/apps/{slug}/data/{service}/logins/delete", s.dataLogin(store.DataLoginDelete, s.deleteDataLogin))
	s.handle(api, "POST /admin/v1/apps/{slug}/data/{service}/logins/delete/test", s.dataLogin(store.DataLoginDelete, s.testDataLogin))
	s.handle(api, "POST /admin/v1/apps/{slug}/data/{service}/isolation-runs", s.queueIsolationRun)
	s.handle(api, "GET /admin/v1/apps/{slug}/isolation", s.appIsolation)
	s.handle(api, "POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}/data-runs", s.queueDataRun)
	s.handle(api, "GET /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}/data-runs", s.listBindingDataRuns)
	s.handle(api, "GET /admin/v1/data-runs", s.listDataRuns)
	s.handle(api, "GET /admin/v1/data-runs/{id}", s.getDataRun)
	s.handle(api, "POST /admin/v1/data-runs/{id}", s.dataRunAction) // {id}:vouch, an erasure (ADR 0012 §23)
	s.handle(api, "GET /admin/v1/users/{uid}/data-erasures", s.userDataErasures)
	s.handle(api, "GET /v1/tenants/{tid}/apps/{app}/data", s.tenantAppData)
	s.handle(api, "GET /v1/tenants/{tid}/apps/{app}/data/runs/{id}", s.tenantDataRun)
	s.handle(api, "GET /admin/v1/tenants/{tid}/signup-links", s.adminSignupCounts)
	s.handle(api, "GET /admin/v1/tenants/{tid}/support-access", s.adminListSupportAccess)
	s.handle(api, "POST /admin/v1/tenants/{tid}/support-access", s.requestSupportAccess)
	s.handle(api, "POST /admin/v1/tenants/{tid}/support-access/{id}", s.endSupportAccess) // {id}:end
	s.handle(api, "GET /admin/v1/stats", s.stats)
	s.handle(api, "GET /admin/v1/readiness", s.getReadiness)
	s.handle(api, "GET /admin/v1/readiness/controls/{id}/tenants", s.listControlTenants)
	s.handle(api, "GET /admin/v1/evidence", s.listEvidence)
	s.handle(api, "POST /admin/v1/evidence", s.recordEvidence)
	s.registerAssistant(api)

	// app backends, authenticated with their client id and secret (contract §7, technical specification §4)
	appAPI := http.NewServeMux()
	s.handle(appAPI, "GET /v1/apps/{app}/changes", s.appChanges)
	s.handle(appAPI, "GET /v1/apps/{app}/snapshot", s.appSnapshot)
	s.handle(appAPI, "GET /v1/apps/{app}/revocations", s.appRevocations)
	s.handle(appAPI, "POST /v1/apps/{app}/api-keys:verify", s.verifyAPIKey)
	s.handle(appAPI, "POST /v1/apps/{app}/tenants/{tid}/data-keys", s.newDataKey)
	s.handle(appAPI, "POST /v1/apps/{app}/tenants/{tid}/usage", s.recordUsage)
	s.handle(appAPI, "POST /v1/apps/{app}/tenants/{tid}/oversight", s.recordOversight)
	s.handle(appAPI, "POST /v1/apps/{app}/tenants/{tid}/audit", s.recordAppEvents)
	s.handle(appAPI, "POST /v1/apps/{app}/tenants/{tid}/approvals", s.requestApproval)
	s.handle(appAPI, "GET /v1/apps/{app}/tenants/{tid}/approvals/{id}", s.getApproval)
	s.handle(appAPI, "POST /v1/apps/{app}/tenants/{tid}/approvals/{id}", s.approvalAction) // {id}:use
	s.handle(appAPI, "POST /v1/apps/{app}/tenants/{tid}/quota:consume", s.consumeQuota)
	s.handle(appAPI, "GET /v1/apps/{app}/tenants/{tid}/entitlements", s.appEntitlements)
	s.handle(appAPI, "POST /v1/apps/{app}/tenants/{tid}/data-keys:unwrap", s.unwrapDataKey)
	s.handle(appAPI, "GET /v1/apps/{app}/placements/{tid}", s.appGetPlacement)
	s.handle(appAPI, "PUT /v1/apps/{app}/placements/{tid}", s.appPutPlacement)
	s.handle(appAPI, "POST /v1/apps/{app}/placements/{tid}", s.appPlacementAction) // {tid}:ready, {tid}:deleted
	s.handle(appAPI, "POST /v1/apps/{app}/placements/{tid}/credentials", s.appPlacementCredentials)
	s.handle(appAPI, "GET /v1/apps/{app}/bindings", s.appListBindings)
	s.handle(appAPI, "GET /v1/apps/{app}/data", s.appData)
	s.handle(appAPI, "GET /v1/apps/{app}/data/erasures", s.appErasures)
	s.handle(appAPI, "POST /v1/apps/{app}/data/erasures/{run}", s.appErasureReport) // {run}:report (the agent)
	s.handle(appAPI, "POST /v1/apps/{app}/users/{uid}", s.appUserAction)            // {uid}:erased
	s.handle(appAPI, "GET /v1/apps/{app}/bindings/{service}", s.appGetBinding)
	s.handle(appAPI, "PUT /v1/apps/{app}/bindings/{service}", s.appPutBinding)
	s.handle(appAPI, "POST /v1/apps/{app}/bindings/{service}", s.appBindingAction) // {service}:ready, {service}:deleted
	s.handle(appAPI, "POST /v1/apps/{app}/bindings/{service}/credentials", s.appBindingCredentials)
	s.handle(appAPI, "POST /v1/apps/{app}/tenants/{tid}/relations", s.appRelations)
	s.handle(appAPI, "POST /v1/apps/{app}/tenants/{tid}", s.appPermissionAction) // {tid}:check, :batch-check, :list-objects

	authed := routed(api, appAPI,
		s.authenticate(s.idempotent(problemUnmatched(api)), s.idempotent(problemUnmatched(appAPI))))
	mux.Handle("/v1/", authed)
	mux.Handle("/admin/v1/", authed)
	if !s.internalApart {
		for _, rt := range s.internalRoutes {
			s.handle(mux, rt.pattern, rt.handler)
		}
	}
	h := s.served(mux)
	s.dispatchTo.CompareAndSwap(nil, &handlerBox{h})
	return h
}

// served is what every listener puts around its routes.
func (s *Server) served(mux *http.ServeMux) http.Handler {
	return s.observe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.countUntrustedForwarded(r)
		if strings.IndexByte(r.URL.Path, 0) >= 0 { // no name or id holds one, and Postgres takes none
			problem(w, http.StatusBadRequest, "bad-request", "the address holds a null character")
			return
		}
		// the deadline covers everything the request waits for, authentication included: nothing then keeps a
		// database connection for longer, however long a lock is held
		if limit := s.requestLimit(r); limit > 0 {
			ctx, cancel := context.WithTimeout(r.Context(), limit)
			defer cancel()
			if limit == longRequestTimeout {
				ctx = store.LongWork(ctx)
				// the server's write timeout would cut the connection long before, and what was done would not be
				// reported; ordinary and streaming routes keep it. A writer that has no deadline needs none.
				_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(limit + longWriteGrace))
			}
			r = r.WithContext(ctx)
		}
		mux.ServeHTTP(w, r)
		// A write on this replica may have revoked tokens (§21): check the database again on the next request rather
		// than after the cache's second.
		if mayHaveRevoked(r) {
			s.revocations.forget()
		}
	}))
}

// mayHaveRevoked says whether r may have written a revocation: a write by a person, an agent, an operator or a SCIM
// connection. Apps' calls and Keycloak's on the internal API are far the most frequent writes, and emptying the cache
// for each would leave it empty; what one of them revokes counts within the cache's second.
func mayHaveRevoked(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	info := reqinfo.From(r.Context())
	if info == nil {
		return true
	}
	switch info.PrincipalKind {
	case "", "app", "internal":
		return false
	}
	return true
}

const (
	// requestTimeout is how long a request may take: less than the server's write timeout (cmd/maturad/serve.go), so
	// that the caller is told.
	requestTimeout = 25 * time.Second
	// longRequestTimeout is for the calls that work through many records.
	longRequestTimeout = 10 * time.Minute
	// longWriteGrace is how long after such a call's deadline its answer may still be written.
	longWriteGrace = 30 * time.Second
)

// timedRoutes holds the routes whose deadline is not requestTimeout; limits says what it is (0: none).
var timedRoutes, timedLimits = func() (*http.ServeMux, map[string]time.Duration) {
	limits := map[string]time.Duration{
		"GET /v1/tenants/{tid}/audit/export": 0, // streams for as long as the receiver keeps reading
		"GET /admin/v1/audit/export":         0, // as the tenant's
		assistantTurnPattern:                 0, // streams; the turn has its own limit (MATURA_ASSISTANT_TURN_TIMEOUT)
	}
	for _, p := range []string{
		"POST /admin/v1/users:import",
		"POST /admin/v1/keys:rewrap",
		"PATCH /admin/v1/apps/{slug}/roles/{name}", // rewrites every tenant that uses the role
		"DELETE /admin/v1/apps/{slug}/roles/{name}",
		"POST /v1/tenants/{tid}/invitations:bulk",
		"GET /v1/tenants/{tid}/exports/{id}/download",
		"POST /v1/tenants/{tid}/apps/{app}/data-export", // reads the app's database; up to the size cap
		"POST /admin/v1/tenants/{tid}/apps/{app}/data-export",
		"GET /v1/apps/{app}/snapshot",
		"POST /scim/v2/tenants/{tid}/Bulk",
		"POST /scim/v2/tenants/{tid}/Groups", // a group may have any number of members
		"PUT /scim/v2/tenants/{tid}/Groups/{id}",
		"PATCH /scim/v2/tenants/{tid}/Groups/{id}",
		"DELETE /scim/v2/tenants/{tid}/Groups/{id}",
		"PUT /v1/tenants/{tid}/apps/{app}",                  // grants the roles of mapped SCIM groups to all their members
		"POST /v1/tenants/{tid}/scim/group-mappings",        // grants the role to every member of the groups it names
		"DELETE /v1/tenants/{tid}/scim/group-mappings/{id}", // revokes it from every member
		// a collection's change reaches up to 1,000 people in the request (more go to the worker)
		"PATCH /v1/tenants/{tid}/role-collections/{id}",
		"DELETE /v1/tenants/{tid}/role-collections/{id}",
		"POST /v1/tenants/{tid}/role-collections/{id}/assignments", // a directory group may have any number of members
		"POST /v1/tenants/{tid}/role-collections/{id}/assignments:bulk",
		"DELETE /v1/tenants/{tid}/role-collections/{id}/assignments/{aid}",
		"POST /v1/tenants/{tid}/grants:revoke",
	} {
		limits[p] = longRequestTimeout
	}
	mux := http.NewServeMux()
	for p := range limits {
		mux.Handle(p, http.NotFoundHandler()) // only matched, never served
	}
	return mux, limits
}()

// requestLimit is how long r may take (0: no limit).
func (s *Server) requestLimit(r *http.Request) time.Duration {
	if _, pattern := timedRoutes.Handler(r); pattern != "" {
		if limit, ok := timedLimits[pattern]; ok {
			return limit
		}
	}
	if s.requestTimeout > 0 {
		return s.requestTimeout
	}
	return requestTimeout
}

// databaseGaveUp says whether Postgres ended a statement at a limit: statement_timeout (or a cancel request) or
// lock_timeout. The transaction was rolled back, so the caller may try again.
func databaseGaveUp(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "57014" || pg.Code == "55P03") // query_canceled, lock_not_available
}

// databaseConflict says whether Postgres ended a transaction because of another one's: a deadlock or a serialization
// failure. It was rolled back, and the same request made again at once usually succeeds.
func databaseConflict(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "40P01" || pg.Code == "40001") // deadlock_detected, serialization_failure
}

// statusProbe takes what the router's own answer to an unmatched request would be, without sending it.
type statusProbe struct {
	header http.Header
	status int
}

func (p *statusProbe) Header() http.Header         { return p.header }
func (p *statusProbe) WriteHeader(code int)        { p.status = code }
func (p *statusProbe) Write(b []byte) (int, error) { return len(b), nil }

// problemUnmatched serves mux, answering a path or method it does not have with a problem document like every other
// error of the API, not the router's plain text.
func problemUnmatched(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h, pattern := mux.Handler(r); pattern == "" {
			p := &statusProbe{header: http.Header{}}
			h.ServeHTTP(p, r)
			switch p.status {
			case http.StatusNotFound:
				problem(w, http.StatusNotFound, "not-found", "not found")
				return
			case http.StatusMethodNotAllowed:
				w.Header().Set("Allow", p.header.Get("Allow"))
				problem(w, http.StatusMethodNotAllowed, "method-not-allowed",
					"this endpoint does not take this method; see the Allow header")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

// timedOut says whether err, or the request itself, ran out of time.
func timedOut(r *http.Request, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(r.Context().Err(), context.DeadlineExceeded)
}

type route struct {
	pattern string
	handler http.HandlerFunc
}

// handle registers h on mux and records the pattern for Routes.
func (s *Server) handle(mux *http.ServeMux, pattern string, h http.HandlerFunc) {
	s.routes = append(s.routes, pattern)
	register(mux, pattern, h)
}

// register registers h on mux, naming the route in the request's log line and metrics.
func register(mux *http.ServeMux, pattern string, h http.HandlerFunc) {
	route := reqinfo.Route(pattern)
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if info := reqinfo.From(r.Context()); info != nil {
			info.Route = route
			noteTenant(info, r.PathValue("tid"))
		}
		h(w, r)
	})
}

// routed records which route of the authenticated API a request is for before next runs, so that requests refused
// before they reach their router are labelled too.
func routed(users, apps *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if info := reqinfo.From(r.Context()); info != nil {
			mux := users
			if _, _, basic := r.BasicAuth(); basic {
				mux = apps
			}
			_, pattern := mux.Handler(r)
			info.Route = reqinfo.Route(pattern)
		}
		next.ServeHTTP(w, r)
	})
}

// Routes returns every "METHOD /path" pattern maturad serves, as registered with http.ServeMux. The /internal/v1
// routes are listed even when EnableInternal has not turned them on or they have their own listener. It builds the
// handler to find them.
func (s *Server) Routes() []string {
	s.Handler()
	out := append([]string(nil), s.routes...)
	if s.assistant == nil { // the assistant's routes exist only while it does
		for _, rt := range s.assistantRoutes() {
			out = append(out, rt.pattern)
		}
	}
	if len(s.internalRoutes) == 0 || s.internalApart {
		for _, rt := range s.internalHandlers() {
			out = append(out, rt.pattern)
		}
	}
	return out
}

// Drain makes the readiness probe fail from now on, so that load balancers stop sending requests before maturad
// stops accepting them. Other requests are served as before.
func (s *Server) Drain() { s.draining.Store(true) }

// DrainOutdated is Drain for a maturad that a newer one's migration has left behind, which readiness says.
func (s *Server) DrainOutdated() { s.outdated.Store(true) }

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if s.outdated.Load() {
		problem(w, http.StatusServiceUnavailable, "not-ready",
			"a newer maturad has migrated the database past what this one can work beside")
		return
	}
	if s.draining.Load() {
		problem(w, http.StatusServiceUnavailable, "shutting-down", "maturad is shutting down")
		return
	}
	if err := s.store.Ping(r.Context()); err != nil {
		problem(w, http.StatusServiceUnavailable, "not-ready", "database unreachable")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// authenticate verifies the caller. App backends (HTTP Basic with client id and secret) go to appNext; users and
// operators (bearer tokens) go to next, after their profile is recorded on first sight or when it changed. The
// caller, request id and client address go into the context for the audit log.
func (s *Server) authenticate(next, appNext http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor := store.Actor{RequestID: requestID(r), IP: s.clientIP(r).String(), UserAgent: r.UserAgent(),
			Via: viaFrom(r.Context())} // set only on the assistant's own calls (assistant_dispatch.go)
		w.Header().Set("X-Request-Id", actor.RequestID)
		if id, secret, ok := r.BasicAuth(); ok {
			check, retry, allowed := s.checkCredential(r, "app", id, secret)
			if !allowed {
				rateLimited(w, "auth", retry)
				return
			}
			app, err := s.store.AuthenticateApp(r.Context(), id, secret)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					check.refused()
				} else {
					check.undecided()
				}
				if !errors.Is(err, store.ErrNotFound) && timedOut(r, err) { // not a verdict on the secret
					s.fail(w, r, err)
					return
				}
				w.Header().Set("WWW-Authenticate", `Basic realm="matura-apps"`)
				problem(w, http.StatusUnauthorized, "unauthenticated", "unknown client id or secret")
				return
			}
			check.accepted()
			actor.Kind, actor.ID = "app", app.ID
			noteCaller(r, actor.Kind, actor.ID)
			if ok, retry := s.limits.apps.Take(app.ID.String()); !ok {
				rateLimited(w, "app", retry)
				return
			}
			ctx := store.WithActor(withPrincipal(r.Context(), Principal{AppID: app.ID}), actor)
			appNext.ServeHTTP(w, r.WithContext(withApp(ctx, app)))
			return
		}
		if s.serveOperatorToken(w, r, actor, next) { // an operator API token (operatortokens.go)
			return
		}
		p, err := s.auth.Authenticate(r)
		var forApp *tokenClients // set when the caller sent an app's token, on the one route that takes it
		// set when the caller sent a token of an organisation's own portal, on the Portal API (portalapi.go)
		var forPortal *tokenClients
		if a, ok := s.auth.(appTokenAuthenticator); err != nil && ok && (appTokenRoute(r) || portalAPIRoute(r)) {
			if q, clients, appErr := a.AuthenticateAppToken(r); appErr == nil && appTokenRoute(r) {
				p, forApp, err = q, &clients, nil
			} else if appErr == nil {
				p, forPortal, err = q, &clients, nil
			}
		}
		if err != nil {
			if r.Header.Get("Authorization") != "" { // a request without a credential is not a refused one
				stats.AuthFailed("token")
			}
			s.allowPortalRefusal(w, r)
			s.unauthenticated(w, err.Error())
			return
		}
		noteCaller(r, "user", p.UserID)
		if ok, retry := s.takeUser(p); !ok { // before anything reads the database
			s.allowPortalRefusal(w, r)
			rateLimited(w, "user", retry)
			return
		}
		if info := reqinfo.From(r.Context()); info != nil && p.TokenTenant != uuid.Nil {
			info.Tenant = p.TokenTenant.String() // replaced by the path's tenant, when the route has one
		}
		if gone, err := s.revoked(r.Context(), p); err != nil {
			s.fail(w, r, err)
			return
		} else if gone {
			stats.AuthFailed("revoked_token")
			s.allowPortalRefusal(w, r)
			w.Header().Set("WWW-Authenticate", s.bearerChallenge()+`, error="invalid_token", error_description="token revoked"`)
			problem(w, http.StatusUnauthorized, "token-revoked", "this token was revoked; sign in again or get a new token")
			return
		}
		profile := store.UserProfile{ID: p.UserID, Email: p.Email, EmailVerified: p.EmailVerified,
			DisplayName: p.Name, Locale: p.Locale}
		if forApp != nil {
			app, ok := s.appOfToken(w, r, p, *forApp)
			if !ok {
				return
			}
			r = r.WithContext(withTokenApp(r.Context(), app))
		} else if forPortal != nil { // records nothing about the person either: the portal's claims are not maturad's
			ctx, ok := s.portalOfToken(w, r, p, *forPortal)
			if !ok {
				return
			}
			r = r.WithContext(ctx)
		} else if last, ok := s.seen.Load(p.UserID); !ok || last.profile != profile ||
			time.Since(last.at) > time.Minute {
			u, err := s.store.UpsertUser(r.Context(), profile)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			if u.Status != "active" {
				problem(w, http.StatusForbidden, "user-inactive", "this account is deactivated")
				return
			}
			s.seen.Store(p.UserID, seenProfile{profile: profile, at: time.Now()})
		}
		p.Kind = kindOf(p.Kind)
		if p.Actor != nil || p.Kind != "human" { // installation operators are people acting themselves
			p.Operator = false
		}
		s.checkOperator(&p)
		actor.Kind, actor.ID, actor.Email = "user", p.UserID, p.Email
		switch {
		case p.Actor != nil: // an agent acting for the person in sub
			if ok, err := s.store.UserActive(r.Context(), p.Actor.ID); err != nil || !ok {
				if err != nil {
					s.fail(w, r, err)
					return
				}
				problem(w, http.StatusForbidden, "user-inactive", "the agent acting for you is deactivated")
				return
			}
			actor.Kind, actor.ID, actor.Email, actor.OnBehalfOf = p.Actor.Kind, p.Actor.ID, "", p.UserID
		case p.Kind == "agent" || p.Kind == "service":
			actor.Kind = p.Kind
		case p.Operator:
			actor.Kind = "operator"
		}
		r = r.WithContext(store.WithActor(withPrincipal(r.Context(), p), actor))
		noteCaller(r, actor.Kind, actor.ID)
		if info := reqinfo.From(r.Context()); info != nil && actor.OnBehalfOf != uuid.Nil {
			info.OnBehalfOf = actor.OnBehalfOf.String()
		}
		if strings.HasPrefix(r.URL.Path, "/admin/") && !p.Operator {
			if p.refused != nil {
				s.fail(w, r, p.refused)
				return
			}
			s.auditDenied(r, "operator-only")
			problem(w, http.StatusForbidden, "operator-only", "this endpoint is for installation operators")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// appTokenRoute says whether r is the route an app may call with its own user's token: the list of that user's
// organisations (technical specification §6). Every other route takes maturad's audience only.
func appTokenRoute(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == "/v1/me/tenants"
}

// portalAPIRoute says whether r is on the Portal API, where an organisation's own portal calls with its client's token
// (docs/review/2026-11-30-portals-roles-linking.md §1.3); portalOfToken decides whether that token may. Every other
// route refuses such a token, as it refuses an app's.
func portalAPIRoute(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/portal/")
}

// appOfToken finds the active app the token is for and checks that its user may still call. It records nothing about
// the user: an app's token reads, and its profile claims are the app's business.
func (s *Server) appOfToken(w http.ResponseWriter, r *http.Request, p Principal, c tokenClients) (store.App, bool) {
	app, err := s.store.AppOfAudience(r.Context(), c.audience, c.azp)
	if errors.Is(err, store.ErrNotFound) {
		s.unauthenticated(w, "invalid access token")
		return app, false
	}
	var active bool
	if err == nil {
		active, err = s.store.UserActive(r.Context(), p.UserID)
	}
	if err != nil {
		s.fail(w, r, err)
		return app, false
	}
	if !active {
		problem(w, http.StatusForbidden, "user-inactive", "this account is deactivated")
		return app, false
	}
	return app, true
}

// checkOperator takes operator access from an account that holds the operator role but may not use it here, and
// notes why. The caller goes on as anyone else would: what they may do as a member of an organisation, they still may.
func (s *Server) checkOperator(p *Principal) {
	switch {
	case !p.Operator:
	case p.ServiceAccount && !s.operatorServiceAccounts:
		p.Operator, p.refused = false, errOperatorServiceAccount
	// an allowed service account signs in with its secret: there is no second factor to ask it for
	case !p.SecondFactor && !s.operatorWithoutSecondFactor && !(p.NamedServiceAccount && s.operatorServiceAccounts):
		p.Operator, p.refused = false, errOperatorSecondFactor
	}
}

// operatorRoute says whether r is on a route outside /admin/v1 where an operator may do more than anyone else.
func operatorRoute(pattern string) bool {
	return operatorTenantRoutes[pattern] || pattern == "POST /v1/tenants"
}

func (s *Server) unauthenticated(w http.ResponseWriter, detail string) {
	w.Header().Set("WWW-Authenticate", s.bearerChallenge())
	problem(w, http.StatusUnauthorized, "unauthenticated", detail)
}

// --- helpers ------------------------------------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// problemTypePrefix starts every problem type: urn:matura:problem:<name>. A URN needs no domain, and the names are
// part of the API (the ProblemType schema of api/openapi.yaml lists them; TestOpenAPIProblemTypes). Until the
// problem types became URNs they were https://matura.dev/problems/<name>; the SDKs read both.
const problemTypePrefix = "urn:matura:problem:"

func problem(w http.ResponseWriter, status int, typ, detail string) {
	problemWith(w, status, typ, detail, nil)
}

// problemWith adds extension members to the problem (RFC 9457 §3.2).
func problemWith(w http.ResponseWriter, status int, typ, detail string, ext map[string]any) {
	body := map[string]any{
		"type":   problemTypePrefix + typ,
		"title":  http.StatusText(status),
		"status": status,
		"detail": detail,
	}
	for k, v := range ext {
		body[k] = v
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// apiProblem is an error with its own problem type.
type apiProblem struct {
	status      int
	typ, detail string
}

func (e *apiProblem) Error() string { return e.detail }

var (
	errTenantSuspended = &apiProblem{http.StatusForbidden, "tenant-suspended",
		"this organisation is suspended; contact the installation's operators"}
	errTenantPendingDeletion = &apiProblem{http.StatusForbidden, "tenant-pending-deletion",
		"this organisation is scheduled for deletion; an owner can restore it"}
	errSupportAccessRequired = &apiProblem{http.StatusForbidden, "support-access-required",
		"operators see a tenant's admin views only with support access the tenant approved"}
	errSupportReadOnly = &apiProblem{http.StatusForbidden, "support-access-read-only",
		"support access is read-only; change tenants through /admin/v1"}
	errOperatorServiceAccount = &apiProblem{http.StatusForbidden, "operator-service-account",
		"this token is not a person's sign-in: a client's service account is refused operator access, whatever roles " +
			"it holds. Use a person's access token; an installation that accepts service accounts sets " +
			"MATURA_OPERATOR_SERVICE_ACCOUNTS=on"}
	errOperatorSecondFactor = &apiProblem{http.StatusForbidden, "operator-second-factor-required",
		"operator access needs a second factor, and this sign-in shows none (the token's acr is not 2). In a browser, " +
			"sign in again with acr_values=2, as the portal offers; a script sends the account's one-time code as totp " +
			"with the password grant (docs/guide/kubernetes.md, \"A second factor for operators\")"}
	errTokenRevoked = &apiProblem{http.StatusUnauthorized, "token-revoked",
		"this token was revoked; sign in again or get a new token"}
	errTokenTenant = &apiProblem{http.StatusForbidden, "token-tenant-mismatch",
		"an agent's token, delegated ones included, works only in the organisation it was issued for"}
)

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var inv *store.InvalidError
	var lim *store.LimitError
	var taken *store.EmailTakenError
	var ap *apiProblem
	// what the caller's role in an organisation does not allow, their operator role would have
	var oo *store.OwnerOnlyError
	if p := principalFrom(r.Context()); p.refused != nil && operatorRoute(r.Pattern) &&
		(errors.Is(err, errForbidden) || errors.As(err, &oo)) {
		err = p.refused
	}
	switch {
	case errors.As(err, &ap):
		if ap == errSupportAccessRequired || ap == errSupportReadOnly || ap == errOperatorServiceAccount ||
			ap == errOperatorSecondFactor ||
			ap == errDirectAdd || ap == errTempPasswordDomain {
			s.auditDenied(r, ap.typ)
		}
		if ap == errTokenRevoked { // as for a token refused everywhere
			w.Header().Set("WWW-Authenticate", s.bearerChallenge()+`, error="invalid_token", error_description="token revoked"`)
		}
		problem(w, ap.status, ap.typ, ap.detail)
	case errors.As(err, &lim):
		ext := map[string]any{"limit": lim.Limit}
		if lim.Max != nil {
			ext["max"], ext["used"] = *lim.Max, lim.Used
		}
		problemWith(w, http.StatusPaymentRequired, "plan-limit", lim.Msg, ext)
	case errors.Is(err, store.ErrTenantSuspended): // to an app's backend; members get errTenantSuspended (403)
		problem(w, http.StatusConflict, "tenant-suspended", err.Error())
	case errors.Is(err, store.ErrTenantKeysOff):
		problem(w, http.StatusNotImplemented, "tenant-keys-off", err.Error())
	case errors.Is(err, store.ErrTenantKeyDestroyed):
		problem(w, http.StatusGone, "tenant-key-destroyed", err.Error())
	case errors.As(err, new(*store.TenantKeyUnavailableError)):
		problem(w, http.StatusServiceUnavailable, "tenant-key-unavailable", err.Error())
	case errors.Is(err, store.ErrSupportAccessOff):
		s.auditDenied(r, "support-access-off")
		problem(w, http.StatusForbidden, "support-access-off", err.Error())
	case errors.Is(err, store.ErrBadCursor):
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
	case errors.Is(err, store.ErrTooManyRows):
		problem(w, http.StatusUnprocessableEntity, "too-many-rows", err.Error())
	case errors.As(err, &inv):
		problem(w, http.StatusUnprocessableEntity, "invalid", inv.Msg)
	case errors.Is(err, store.ErrNotFound):
		problem(w, http.StatusNotFound, "not-found", "not found")
	case errors.As(err, &taken): // before ErrConflict, which it also is
		// the holder is for whoever runs the installation, not for the caller
		s.log.WarnContext(r.Context(), "an email address belongs to another account", "path", r.URL.Path,
			"holder", taken.Holder)
		problem(w, http.StatusConflict, "email-in-use", "this email address already belongs to another account here, "+
			"usually because the sign-in account was deleted and made again. Ask the operator of this installation to "+
			"delete the old account (Installation, then Users), then try again.")
	case errors.Is(err, store.ErrConflict):
		// the code says that it is a conflict; the detail is for people
		problem(w, http.StatusConflict, "conflict", strings.TrimPrefix(err.Error(), store.ErrConflict.Error()+": "))
	case errors.Is(err, store.ErrVersion):
		problem(w, http.StatusPreconditionFailed, "version-mismatch", "changed since you read it; reload and retry")
	case errors.As(err, &oo):
		s.auditDenied(r, "forbidden")
		problem(w, http.StatusForbidden, "forbidden", oo.Msg)
	case errors.Is(err, errForbidden):
		s.auditDenied(r, "forbidden")
		problem(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, errIPNotAllowed):
		s.auditDenied(r, "ip-not-allowed")
		problem(w, http.StatusForbidden, "ip-not-allowed", err.Error())
	case timedOut(r, err) || databaseGaveUp(err):
		s.log.ErrorContext(r.Context(), "request timed out", "method", r.Method, "path", r.URL.Path, "err", err)
		w.Header().Set("Retry-After", "5")
		problem(w, http.StatusServiceUnavailable, "timeout", "the request took too long and was stopped; what it had "+
			"not committed was not done. Try again")
	case databaseConflict(err):
		s.log.WarnContext(r.Context(), "request met another change", "method", r.Method, "path", r.URL.Path, "err", err)
		w.Header().Set("Retry-After", "1")
		problem(w, http.StatusServiceUnavailable, "busy", "another change of the same records was under way and this one "+
			"was not committed. Try again")
	default:
		s.log.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		problem(w, http.StatusInternalServerError, "internal", "something went wrong")
	}
}

var errForbidden = errors.New("you do not have permission to do this")

// maxBody is how large a request body may be, on every route but the import and SCIM groups (bodyLimit).
const maxBody = 1 << 20

// bodyLimit is how large the body of r may be, in bytes.
func bodyLimit(r *http.Request) int64 {
	if r.URL.Path == importPath {
		return maxImportBody
	}
	if strings.HasPrefix(r.URL.Path, "/scim/v2/") {
		return scimBodyLimit(r)
	}
	return maxBody
}

// bodyRefused answers a request whose body could not be read or is not the JSON it must be.
func bodyRefused(w http.ResponseWriter, err error) {
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		problem(w, http.StatusRequestEntityTooLarge, "too-large",
			fmt.Sprintf("the request body is over %d MiB, the most this endpoint takes", large.Limit>>20))
		return
	}
	problem(w, http.StatusBadRequest, "bad-request", "invalid JSON body: "+jsonProblem(err))
}

// jsonProblem says what is wrong with a JSON body without the names of Go's types.
func jsonProblem(err error) string {
	var wrong *json.UnmarshalTypeError
	if !errors.As(err, &wrong) {
		return strings.TrimPrefix(err.Error(), "json: ")
	}
	want := "another kind of value"
	switch t := wrong.Type; {
	case t == nil:
	case t.Kind() == reflect.String, t.Implements(textType), reflect.PointerTo(t).Implements(textType):
		want = "a string"
	case t.Kind() == reflect.Bool:
		want = "true or false"
	case t.Kind() >= reflect.Int && t.Kind() <= reflect.Float64:
		want = "a number"
	case t.Kind() == reflect.Slice, t.Kind() == reflect.Array:
		want = "a list"
	case t.Kind() == reflect.Struct, t.Kind() == reflect.Map:
		want = "an object"
	}
	what := "the body"
	if wrong.Field != "" {
		what = strconv.Quote(wrong.Field)
	}
	return what + " must be " + want + ", not " + wrong.Value
}

var textType = reflect.TypeFor[encoding.TextUnmarshaler]()

// decode reads the request body, one JSON value and nothing after it, into v. It answers the request itself when that
// fails.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, bodyLimit(r)))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		switch _, more := dec.Token(); {
		case more == io.EOF:
			return true
		case errors.As(more, new(*http.MaxBytesError)):
			err = more
		default:
			err = errors.New("there is more after the JSON value")
		}
	}
	bodyRefused(w, err)
	return false
}

func pathUUID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		// an id that cannot exist is reported like one that does not: no hint either way
		problem(w, http.StatusNotFound, "not-found", "not found")
		return uuid.Nil, false
	}
	return id, true
}

// ifMatch reads If-Match: 0 when it is not given, store.VersionUnsaved for "0", the version of settings never saved.
func ifMatch(r *http.Request) (int64, error) {
	h := strings.Trim(strings.TrimPrefix(r.Header.Get("If-Match"), "W/"), `"`)
	if h == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(h, 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("If-Match must be the resource's version")
	}
	if v == 0 {
		return store.VersionUnsaved, nil
	}
	return v, nil
}

// operatorTenantRoutes are the tenant routes where operators act with operator scope: the tenant record, its
// lifecycle, its placements, its entitlements, its usage and its security policy. Everything else in a tenant is the
// tenant's own business: operators see it only through support access (read-only).
var operatorTenantRoutes = map[string]bool{
	"GET /v1/tenants/{tid}": true, "PATCH /v1/tenants/{tid}": true, "DELETE /v1/tenants/{tid}": true,
	"POST /v1/tenants/{tid}": true, "GET /v1/tenants/{tid}/placements": true, "GET /v1/tenants/{tid}/bindings": true,
	"GET /v1/tenants/{tid}/entitlements": true, "GET /v1/tenants/{tid}/usage": true,
	// an operator can lift an IP allow-list that locked a tenant out
	"GET /v1/tenants/{tid}/security-policy": true, "PUT /v1/tenants/{tid}/security-policy": true,
}

// pendingDeletionRoutes are what members may still do while a deleted tenant can be restored: read it, restore it,
// and repeat the deletion (no change).
var pendingDeletionRoutes = map[string]bool{"GET /v1/tenants/{tid}": true, "POST /v1/tenants/{tid}": true,
	"DELETE /v1/tenants/{tid}": true}

// tenantAccess returns the scope for acting in a tenant. Members may read; owners and admins may manage.
// Non-members get ErrNotFound so tenant ids cannot be probed. A suspended tenant refuses its members
// (tenant-suspended), as does one pending deletion except to read it and restore it. Operators have operator scope
// on operatorTenantRoutes; elsewhere they act as members of tenants they belong to, and otherwise need active
// support access, which allows reads only, in the tenant's own scope.
func (s *Server) tenantAccess(r *http.Request, tid uuid.UUID, manage bool) (store.Scope, store.Membership, error) {
	sc, m, err := s.tenantScope(r, tid, manage)
	// An operator whose operator access was refused acts as anyone else. When that is not enough, because they are no
	// member here (support access is the operator's) or the route is one operators have more on, say why.
	if refused := principalFrom(r.Context()).refused; refused != nil && err != nil &&
		(errors.Is(err, store.ErrNotFound) || (operatorTenantRoutes[r.Pattern] && isRefusal(err))) {
		err = refused
	}
	return sc, m, err
}

// isRefusal says whether err is a decision about the caller, not a failure to decide.
func isRefusal(err error) bool {
	return errors.Is(err, errForbidden) || errors.Is(err, errIPNotAllowed) || errors.As(err, new(*apiProblem))
}

// tenantScope is tenantAccess before it explains a refused operator.
func (s *Server) tenantScope(r *http.Request, tid uuid.UUID, manage bool) (store.Scope, store.Membership, error) {
	p := principalFrom(r.Context())
	// an operator token acts with operator scope on the routes where operators do, and is nobody's member: what its
	// scopes allow was decided before it got here (operatortokens.go)
	if p.OperatorTokenID != uuid.Nil {
		if p.Operator && operatorTenantRoutes[r.Pattern] {
			return store.Scope{Operator: true}.InTenant(tid), store.Membership{TenantRole: "operator"}, nil
		}
		return store.Scope{}, store.Membership{}, errForbidden
	}
	// an agent's token, its own or one delegated to it, is good in the tenant it was issued for and nowhere else
	// (§20.3); the answer is the same whether or not the person or agent belongs to the other tenant
	if !p.isPerson() && p.TokenTenant != tid {
		return store.Scope{}, store.Membership{}, errTokenTenant
	}
	if p.Operator && operatorTenantRoutes[r.Pattern] {
		return store.Scope{UserID: p.UserID, Operator: true}.InTenant(tid), store.Membership{TenantRole: "operator"}, nil
	}
	sc := store.Scope{UserID: p.UserID}.InTenant(tid)
	m, status, err := s.store.TenantAccessOf(r.Context(), tid, p.UserID)
	if errors.Is(err, store.ErrNotFound) && p.Operator {
		if _, err := s.store.UseSupportAccess(r.Context(), tid, p.UserID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return sc, m, errSupportAccessRequired
			}
			return sc, m, err
		}
		if r.Method != http.MethodGet {
			return sc, m, errSupportReadOnly
		}
		return sc, store.Membership{TenantRole: "support"}, nil
	}
	if err != nil {
		return sc, m, err
	}
	if p.isPerson() {
		if gone, err := s.revokedIn(r.Context(), p, tid); err != nil {
			return sc, m, err
		} else if gone {
			return sc, m, errTokenRevoked
		}
	}
	switch status {
	case "active":
	case "suspended":
		return sc, m, errTenantSuspended
	case "pending_deletion":
		if !pendingDeletionRoutes[r.Pattern] {
			return sc, m, errTenantPendingDeletion
		}
	default:
		return sc, m, store.ErrNotFound
	}
	if err := s.checkIP(r, tid); err != nil {
		return sc, m, err
	}
	// a delegated call has at most what both the person and the agent (a plain member) may do
	if manage && (!p.isPerson() || (m.TenantRole != "owner" && m.TenantRole != "admin")) {
		return sc, m, errForbidden
	}
	return sc, m, nil
}
