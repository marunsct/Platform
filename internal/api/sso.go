// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/outbound"
	"github.com/marunsct/Platform/internal/social"
	"github.com/marunsct/Platform/internal/store"
)

// ssoAlias is the Keycloak alias of a tenant's identity provider. The prefix keeps it apart from the social sign-in
// providers' aliases (google, github), which Keycloak's sign-in page and kc_idp_hint would otherwise confuse with it.
func ssoAlias(slug string) string { return "t-" + slug }

// Enterprise SSO (TS13): verified domains, one identity provider per tenant brokered by Keycloak, and home-realm
// discovery.

// TXTResolver looks up DNS TXT records; *net.Resolver is one.
type TXTResolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// SetResolver replaces the DNS resolver used for domain verification (tests).
func (s *Server) SetResolver(r TXTResolver) { s.resolver = r }

// AllowHTTPIdentityProviders lets identity-provider discovery and metadata URLs use plain HTTP (development only).
var AllowHTTPIdentityProviders bool

// Keycloak authentication flows the realm defines for tenant identity providers (keycloak/realm/matura-realm.json).
const (
	ssoFirstLoginFlow = "matura sso first login"
	ssoPostLoginFlow  = "matura sso post login"
	challengePrefix   = store.DomainChallengePrefix
	challengeValue    = store.DomainChallengeValue
	// a realm flow that came with the sign-in policy steps SSO-only depends on: its presence shows the realm has them
	// (the admin role maturad holds may list flows, not read their steps or bindings)
	ssoOnlyFlow = "matura reset credentials"
)

type domainOut struct {
	store.Domain
	Verified    bool   `json:"verified"`
	RecordName  string `json:"record_name"`
	RecordValue string `json:"record_value"`
}

func toDomainOut(d store.Domain) domainOut {
	return domainOut{Domain: d, Verified: d.VerifiedAt != nil, RecordName: challengePrefix + d.Domain,
		RecordValue: challengeValue + d.Challenge}
}

func (s *Server) listDomains(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	list, err := s.store.ListDomains(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]domainOut, 0, len(list))
	for _, d := range list {
		out = append(out, toDomainOut(d))
	}
	// whether an identity provider is connected and required, so that a page about the domains (the organisation's
	// home) need not ask GET …/sso, which answers 404 while there is none
	sso := map[string]bool{"connected": false, "sso_only": false}
	switch c, err := s.store.GetSSO(r.Context(), sc, tid); {
	case err == nil:
		sso["connected"], sso["sso_only"] = true, c.SSOOnly
	case !errors.Is(err, store.ErrNotFound):
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "sso": sso})
}

func (s *Server) addDomain(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		Domain string `json:"domain"`
	}
	if !decode(w, r, &in) {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		s.fail(w, r, err)
		return
	}
	d, err := s.store.AddDomain(r.Context(), sc, tid, in.Domain, base64.RawURLEncoding.EncodeToString(b))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toDomainOut(d))
}

// verifyDomain serves POST …/domains/{domain}:verify: it looks for the TXT record and marks the domain verified.
func (s *Server) verifyDomain(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	name, found := strings.CutSuffix(r.PathValue("domain"), ":verify")
	if !found {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	d, err := s.store.GetDomain(r.Context(), sc, tid, name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var resolver TXTResolver = net.DefaultResolver
	if s.resolver != nil {
		resolver = s.resolver
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	records, lookupErr := resolver.LookupTXT(ctx, challengePrefix+d.Domain)
	cancel()
	checkErr := ""
	switch {
	case slices.Contains(records, challengeValue+d.Challenge):
	case lookupErr != nil:
		// the resolver's own words name the server it asked: they are for the operator
		s.log.WarnContext(r.Context(), "looking up a domain's challenge", "domain", d.Domain, "err", lookupErr)
		checkErr = "DNS lookup of " + challengePrefix + d.Domain + " failed: " + outbound.DNSErrorClass(lookupErr)
	default:
		checkErr = "no TXT record " + challengeValue + "… with this domain's challenge at " + challengePrefix + d.Domain
	}
	d, err = s.store.RecordDomainCheck(r.Context(), sc, tid, d.Domain, checkErr)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if checkErr != "" {
		problem(w, http.StatusUnprocessableEntity, "domain-not-verified", checkErr)
		return
	}
	writeJSON(w, http.StatusOK, toDomainOut(d))
}

func (s *Server) deleteDomain(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.DeleteDomain(r.Context(), sc, tid, r.PathValue("domain")); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ssoOut is a connection plus what the tenant's IdP administrator needs to configure their side.
type ssoOut struct {
	store.SSOConnection
	IdPHint     string `json:"idp_hint"`
	RedirectURI string `json:"redirect_uri"`           // OIDC redirect URI, SAML assertion consumer service URL
	EntityID    string `json:"entity_id,omitempty"`    // SAML service provider entity id
	MetadataURL string `json:"metadata_url,omitempty"` // SAML service provider metadata
	HasSecret   bool   `json:"has_client_secret"`
	// SignInGroups is what arrived so far, when the connection takes groups from sign-in (GET only)
	SignInGroups *store.SignInGroups `json:"sign_in_groups,omitempty"`
}

func (s *Server) toSSOOut(c store.SSOConnection) ssoOut {
	broker := s.issuer + "/broker/" + c.Alias + "/endpoint"
	out := ssoOut{SSOConnection: c, IdPHint: c.Alias, RedirectURI: broker, HasSecret: len(c.SealedSecret) > 0}
	if c.Protocol == "saml" {
		out.EntityID, out.MetadataURL = s.issuer, broker+"/descriptor"
	}
	return out
}

func (s *Server) getSSO(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	c, err := s.store.GetSSO(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := s.toSSOOut(c)
	if c.Config[store.GroupsClaim] != "" {
		groups, err := s.store.SignInGroups(r.Context(), sc, tid)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out.SignInGroups = &groups
	}
	writeJSON(w, http.StatusOK, out)
}

// ssoFail is fail for a change of the connection, whose refusals over groups from sign-in have codes of their own.
func (s *Server) ssoFail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrSSONotRequired):
		problem(w, http.StatusConflict, "sso-not-required", err.Error())
	case errors.Is(err, store.ErrGroupsClaimSet):
		problem(w, http.StatusConflict, "groups-claim-set", err.Error())
	default:
		s.fail(w, r, err)
	}
}

// The connection decides who can sign in as the tenant's people, owners included: whoever runs the identity provider
// can assert any address in a verified domain. So only owners create, change and delete it; admins read it.

// replaceSSO is PUT /v1/tenants/{tid}/sso: new identity-provider settings for the connection (owners; If-Match
// optional). Keycloak's provider is updated in place, so account links stay, and so do sso_only and
// jit_provisioning. An omitted client_secret keeps the stored one; an omitted display_name, default_tenant_role,
// groups_claim or SAML attribute name keeps the current one, and so do both kinds of metadata left out when a file was uploaded.
func (s *Server) replaceSSO(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in ssoIn
	if !decode(w, r, &in) {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ver, err := ifMatch(r)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	if !s.needKeycloak(w) {
		return
	}
	// one change at a time: a change that keeps Keycloak's settings must not put old ones back over new ones
	release, err := s.store.LockSSOSetup(r.Context(), tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer release()
	cur, err := s.store.GetSSO(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if ver != 0 && ver != cur.Version { // before Keycloak is changed
		s.fail(w, r, store.ErrVersion)
		return
	}
	if in.Protocol != cur.Protocol {
		s.fail(w, r, &store.InvalidError{Msg: "protocol must stay " + cur.Protocol + ": to change it, delete the " +
			"connection and create it again"})
		return
	}
	keep := func(v *string, current string) {
		if *v == "" {
			*v = current
		}
	}
	keep(&in.DisplayName, cur.DisplayName)
	if in.GroupsClaim == nil {
		in.GroupsClaim = new(string)
		*in.GroupsClaim = cur.Config[store.GroupsClaim]
	}
	if err := checkGroupsClaim(*in.GroupsClaim); err != nil {
		s.fail(w, r, err)
		return
	}
	if *in.GroupsClaim != "" && !cur.SSOOnly { // before Keycloak is changed
		s.ssoFail(w, r, store.ErrSSONotRequired)
		return
	}
	if in.Protocol == "saml" {
		keep(&in.EmailAttribute, cur.Config["email_attribute"])
		keep(&in.FirstNameAttr, cur.Config["first_name_attribute"])
		keep(&in.LastNameAttr, cur.Config["last_name_attribute"])
		if in.MetadataURL == "" && in.MetadataXML == "" && cur.Config["metadata_source"] == metadataFromFile {
			idp, err := s.kc.IdentityProvider(r.Context(), cur.Alias)
			switch {
			case errors.Is(err, keycloak.ErrNotFound):
				s.fail(w, r, &store.InvalidError{Msg: "the identity provider's settings are gone from Keycloak: " +
					"upload the metadata file again"})
				return
			case err != nil:
				s.kcFail(w, r, err)
				return
			}
			in.uploaded = &uploadedMetadata{settings: idp.Config, stored: cur.Config}
		}
	}
	secret := in.ClientSecret
	if in.Protocol == "oidc" && secret == "" {
		if secret, err = s.storedClientSecret(tid, cur); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	in.ClientSecret = secret
	update, ok := s.putIdentityProvider(w, r, tid, cur.Alias, in)
	if !ok {
		return
	}
	update.DefaultTenantRole = in.DefaultTenantRole
	c, err := s.store.UpdateSSO(r.Context(), sc, tid, update, ver, "sso.updated")
	if err != nil {
		s.log.ErrorContext(r.Context(), "the identity provider was updated in Keycloak but not saved; send the change "+
			"again", "alias", cur.Alias, "err", err)
		s.ssoFail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(c.Version))
	writeJSON(w, http.StatusOK, s.toSSOOut(c))
}

// refreshSSO is POST /v1/tenants/{tid}/sso:refresh (owners and admins): Keycloak reads the stored discovery document
// or metadata URL again and the identity provider is updated with what it finds there, for example a new signing
// certificate. Nothing is retyped and nothing else changes.
func (s *Server) refreshSSO(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.needKeycloak(w) {
		return
	}
	release, err := s.store.LockSSOSetup(r.Context(), tid) // as replaceSSO
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer release()
	cur, err := s.store.GetSSO(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if cur.Config["metadata_source"] == metadataFromFile {
		problem(w, http.StatusConflict, "metadata-uploaded", "this connection's metadata was uploaded as a file, so "+
			"there is nothing to read again: upload the new file")
		return
	}
	claim := cur.Config[store.GroupsClaim]
	in := ssoIn{Protocol: cur.Protocol, DisplayName: cur.DisplayName, GroupsClaim: &claim}
	switch cur.Protocol {
	case "oidc":
		in.DiscoveryURL, in.ClientID = cur.Config["discovery_url"], cur.Config["client_id"]
		if in.ClientSecret, err = s.storedClientSecret(tid, cur); err != nil {
			s.fail(w, r, err)
			return
		}
	case "saml":
		in.MetadataURL, in.EmailAttribute = cur.Config["metadata_url"], cur.Config["email_attribute"]
		in.FirstNameAttr, in.LastNameAttr = cur.Config["first_name_attribute"], cur.Config["last_name_attribute"]
	}
	update, ok := s.putIdentityProvider(w, r, tid, cur.Alias, in)
	if !ok {
		return
	}
	update.SealedSecret = nil // the same secret, still sealed as it was
	c, err := s.store.UpdateSSO(r.Context(), sc, tid, update, 0, "sso.refreshed")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(c.Version))
	writeJSON(w, http.StatusOK, s.toSSOOut(c))
}

// storedClientSecret opens the connection's sealed OIDC client secret.
func (s *Server) storedClientSecret(tid uuid.UUID, c store.SSOConnection) (string, error) {
	if len(c.SealedSecret) == 0 {
		return "", &store.InvalidError{Msg: "client_secret is required: none is stored"}
	}
	b, err := s.store.ForTenant(s.keys, tid).Open(c.SealedSecret, store.SSOAAD(tid))
	if err != nil {
		return "", fmt.Errorf("opening the stored client secret: %w", err)
	}
	return string(b), nil
}

// putIdentityProvider has Keycloak read the identity provider's settings for in and brings the provider with this
// alias to them. It answers the request itself when that fails. The update it returns has everything but the
// default tenant role.
func (s *Server) putIdentityProvider(w http.ResponseWriter, r *http.Request, tid uuid.UUID, alias string,
	in ssoIn) (store.SSOUpdate, bool) {
	idp, mappers, cfg, err := s.identityProvider(r.Context(), alias, in)
	var inv *store.InvalidError
	switch {
	case errors.As(err, &inv):
		s.fail(w, r, err)
		return store.SSOUpdate{}, false
	case errors.Is(err, keycloak.ErrNotFound) || isBadRequest(err):
		problem(w, http.StatusUnprocessableEntity, "invalid", unreadableMetadata)
		return store.SSOUpdate{}, false
	case err != nil:
		s.kcFail(w, r, err)
		return store.SSOUpdate{}, false
	}
	var sealed []byte
	if in.Protocol == "oidc" {
		if sealed, err = s.store.ForTenant(s.keys, tid).Seal([]byte(in.ClientSecret), store.SSOAAD(tid)); err != nil {
			s.fail(w, r, err)
			return store.SSOUpdate{}, false
		}
	}
	if err := s.kc.PutIdentityProvider(r.Context(), idp, mappers); err != nil {
		s.kcFail(w, r, err)
		return store.SSOUpdate{}, false
	}
	return store.SSOUpdate{DisplayName: in.DisplayName, Config: cfg, SealedSecret: sealed,
		CertificateExpiresAt: certificateExpiry(idp.Config)}, true
}

// certificateExpiry is when the last of a SAML identity provider's signing certificates expires, from the
// configuration Keycloak imported (signingCertificate: base64 DER, several separated by commas). Sign-ins fail once
// all of them have expired. nil when there is none that parses.
func certificateExpiry(cfg map[string]string) *time.Time {
	var last *time.Time
	for _, c := range strings.Split(cfg["signingCertificate"], ",") {
		der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(c), ""))
		if err != nil || len(der) == 0 {
			continue
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			continue
		}
		if t := cert.NotAfter.UTC(); last == nil || t.After(*last) {
			last = &t
		}
	}
	return last
}

// updateSSO changes the connection's settings that need no change at Keycloak: whether SSO is required, and
// whether signing in makes people members (jit_provisioning).
func (s *Server) updateSSO(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		SSOOnly *bool   `json:"sso_only"`
		JIT     *string `json:"jit_provisioning"`
	}
	if !decode(w, r, &in) {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if in.SSOOnly == nil && in.JIT == nil {
		s.fail(w, r, &store.InvalidError{Msg: "send sso_only, jit_provisioning or both"})
		return
	}
	var change store.SSOSwitches
	change.SSOOnly = in.SSOOnly
	if in.JIT != nil {
		switch *in.JIT {
		case "on", "off":
			on := *in.JIT == "on"
			change.JIT = &on
		default:
			s.fail(w, r, &store.InvalidError{Msg: "jit_provisioning must be on or off"})
			return
		}
	}
	ver, err := ifMatch(r)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	// Turning it on in a realm whose flows do not ask maturad would require nothing, so say so instead.
	if in.SSOOnly != nil && *in.SSOOnly {
		if !s.needKeycloak(w) {
			return
		}
		ok, err := s.kc.FlowExists(r.Context(), ssoOnlyFlow)
		if err != nil {
			s.kcFail(w, r, err)
			return
		}
		if !ok {
			problem(w, http.StatusUnprocessableEntity, "realm-outdated", "the Keycloak realm has no \""+ssoOnlyFlow+
				"\" flow, so single sign-on cannot be required: the operator must update the realm's authentication flows")
			return
		}
	}
	c, err := s.store.SetSSOSwitches(r.Context(), sc, tid, change, ver)
	if err != nil {
		s.ssoFail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(c.Version))
	writeJSON(w, http.StatusOK, s.toSSOOut(c))
}

type ssoIn struct {
	Protocol          string `json:"protocol"`
	DisplayName       string `json:"display_name"`
	DiscoveryURL      string `json:"discovery_url"` // OIDC: issuer or its /.well-known/openid-configuration
	ClientID          string `json:"client_id"`
	ClientSecret      string `json:"client_secret"`
	MetadataURL       string `json:"metadata_url"` // SAML: this or metadata_xml
	MetadataXML       string `json:"metadata_xml"`
	EmailAttribute    string `json:"email_attribute"`
	FirstNameAttr     string `json:"first_name_attribute"`
	LastNameAttr      string `json:"last_name_attribute"`
	DefaultTenantRole string `json:"default_tenant_role"`
	// GroupsClaim is the OIDC claim or SAML attribute with the person's groups; nil keeps it, "" takes none
	GroupsClaim *string `json:"groups_claim"`

	uploaded *uploadedMetadata // set by replaceSSO when the metadata uploaded earlier stays
}

// ssoGroupsAttribute is the user attribute in Keycloak that holds the groups the identity provider sent at the last
// sign-in; the extension passes them on (MaturaSsoAuthenticator).
const ssoGroupsAttribute = "matura_sso_groups"

func checkGroupsClaim(name string) error {
	printable := !strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r > '~' })
	if len(name) > 255 || !printable || strings.TrimSpace(name) != name {
		return &store.InvalidError{Msg: "groups_claim is at most 255 printable ASCII characters, without a space at " +
			"either end"}
	}
	return nil
}

// uploadedMetadata is what is left of a SAML metadata file, which is not kept: what Keycloak read from it, and the
// connection's stored config.
type uploadedMetadata struct{ settings, stored map[string]string }

const (
	// metadataFromFile is metadata_source in the config of a connection whose metadata was uploaded; one made from an
	// address has none.
	metadataFromFile   = "file"
	maxMetadataFile    = 256 << 10
	unreadableMetadata = "Keycloak could not read the identity provider's discovery document or metadata"
)

// checkMetadataFile refuses what is no SAML metadata before Keycloak sees it. It looks at the text only: Keycloak's
// parser is the one that reads the XML. Bytes that are not UTF-8 have become U+FFFD when the request was decoded.
func checkMetadataFile(file string) error {
	refuse := func(msg string) error { return &store.InvalidError{Msg: "metadata_xml " + msg} }
	upper := strings.ToUpper(file)
	switch {
	case len(file) > maxMetadataFile:
		return refuse("is larger than 256 kB")
	case strings.ContainsAny(file, "\x00\uFFFD"):
		return refuse("is not UTF-8 text")
	case strings.Contains(upper, "<!DOCTYPE") || strings.Contains(upper, "<!ENTITY"):
		return refuse("must not contain a document type declaration")
	case !strings.Contains(file, "EntityDescriptor"):
		return refuse("is not SAML metadata: it has no EntityDescriptor")
	}
	return nil
}

func checkIdPURL(field, raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && AllowHTTPIdentityProviders)) {
		return "", &store.InvalidError{Msg: field + " must be an https URL"}
	}
	return u.String(), nil
}

// idpServerURLs are the settings of an imported identity provider that Keycloak itself calls. (With single logout between
// servers, singleLogoutServiceUrl would be one more.)
var idpServerURLs = []string{"tokenUrl", "jwksUrl", "userInfoUrl", "logoutUrl", "tokenIntrospectionUrl",
	"artifactResolutionServiceUrl", "metadataDescriptorUrl"}

// checkIdPTarget refuses an address a tenant may not have Keycloak call (§9.5). A refusal reads like a document
// Keycloak could not read.
func (s *Server) checkIdPTarget(ctx context.Context, u string) error {
	if err := s.outbound.CheckURL(ctx, u); err != nil {
		s.log.WarnContext(ctx, "identity provider URL refused", "url", u, "err", err)
		return keycloak.ErrNotFound
	}
	return nil
}

// importIdP has Keycloak read a tenant's discovery document or metadata. Keycloak does the fetching, so maturad
// checks first that the URL, and then that the endpoints found there, are targets a tenant may name.
func (s *Server) importIdP(ctx context.Context, protocol, fromURL string) (map[string]string, error) {
	if err := s.checkIdPTarget(ctx, fromURL); err != nil {
		return nil, err
	}
	cfg, err := s.kc.ImportConfig(ctx, protocol, fromURL)
	if err != nil {
		return nil, err
	}
	return cfg, s.checkIdPEndpoints(ctx, cfg)
}

// importIdPFile is importIdP for an uploaded SAML metadata file.
func (s *Server) importIdPFile(ctx context.Context, file string) (map[string]string, error) {
	cfg, err := s.kc.ImportConfigFile(ctx, "saml", []byte(file))
	var kerr *keycloak.Error
	if errors.As(err, &kerr) && kerr.Status == http.StatusInternalServerError { // its parser gave up
		s.log.WarnContext(ctx, "keycloak could not read an uploaded metadata file", "err", err)
		return nil, keycloak.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if cfg["singleSignOnServiceUrl"] == "" { // read, but it describes no identity provider
		return nil, keycloak.ErrNotFound
	}
	return cfg, s.checkIdPEndpoints(ctx, cfg)
}

func (s *Server) checkIdPEndpoints(ctx context.Context, cfg map[string]string) error {
	for _, k := range idpServerURLs {
		if u := cfg[k]; u != "" {
			if err := s.checkIdPTarget(ctx, u); err != nil {
				return err
			}
		}
	}
	return nil
}

// samlMetadata is the identity provider's settings from in's metadata, and what the connection stores about where
// they came from.
func (s *Server) samlMetadata(ctx context.Context, in ssoIn) (cfg, source map[string]string, err error) {
	switch {
	case in.uploaded != nil:
		source = map[string]string{}
		for _, k := range []string{"metadata_source", "metadata_sha256", "metadata_uploaded_at"} {
			source[k] = in.uploaded.stored[k]
		}
		return in.uploaded.settings, source, nil
	case in.MetadataURL != "" && in.MetadataXML != "":
		return nil, nil, &store.InvalidError{Msg: "send metadata_url or metadata_xml, not both"}
	case in.MetadataXML != "":
		if err := checkMetadataFile(in.MetadataXML); err != nil {
			return nil, nil, err
		}
		sum := sha256.Sum256([]byte(in.MetadataXML))
		cfg, err = s.importIdPFile(ctx, in.MetadataXML)
		return cfg, map[string]string{"metadata_source": metadataFromFile, "metadata_sha256": hex.EncodeToString(sum[:]),
			"metadata_uploaded_at": time.Now().UTC().Format(time.RFC3339)}, err
	case in.MetadataURL != "":
		u, err := checkIdPURL("metadata_url", in.MetadataURL)
		if err != nil {
			return nil, nil, err
		}
		cfg, err = s.importIdP(ctx, "saml", u)
		return cfg, map[string]string{"metadata_url": u}, err
	}
	return nil, nil, &store.InvalidError{Msg: "metadata_url or metadata_xml is required for SAML"}
}

// identityProvider builds the Keycloak identity provider and mappers for a tenant connection.
func (s *Server) identityProvider(ctx context.Context, alias string, in ssoIn) (keycloak.IdentityProvider, []keycloak.IdentityProviderMapper, map[string]string, error) {
	idp := keycloak.IdentityProvider{Alias: alias, DisplayName: in.DisplayName, ProviderID: in.Protocol, Enabled: true,
		TrustEmail: true, HideOnLogin: true, FirstBrokerLoginFlowAlias: ssoFirstLoginFlow,
		PostBrokerLoginFlowAlias: ssoPostLoginFlow}
	mapper := func(name, typ string, cfg map[string]string) keycloak.IdentityProviderMapper {
		cfg["syncMode"] = "INHERIT"
		return keycloak.IdentityProviderMapper{Name: name, IdentityProviderAlias: alias, IdentityProviderMapper: typ,
			Config: cfg}
	}
	var mappers []keycloak.IdentityProviderMapper
	var stored map[string]string
	switch in.Protocol {
	case "oidc":
		u, err := checkIdPURL("discovery_url", in.DiscoveryURL)
		if err != nil {
			return idp, nil, nil, err
		}
		if !strings.Contains(u, "/.well-known/") {
			u = strings.TrimRight(u, "/") + "/.well-known/openid-configuration"
		}
		if in.ClientID == "" || in.ClientSecret == "" {
			return idp, nil, nil, &store.InvalidError{Msg: "client_id and client_secret are required for OIDC"}
		}
		cfg, err := s.importIdP(ctx, "oidc", u)
		if err != nil {
			return idp, nil, nil, err
		}
		cfg["clientId"], cfg["clientSecret"] = in.ClientID, in.ClientSecret
		cfg["clientAuthMethod"], cfg["defaultScope"], cfg["syncMode"] = "client_secret_post", "openid email profile", "IMPORT"
		cfg["pkceEnabled"], cfg["pkceMethod"] = "true", "S256"
		cfg["validateSignature"], cfg["useJwksUrl"] = "true", "true"
		idp.Config = cfg
		mappers = []keycloak.IdentityProviderMapper{
			mapper("email", "oidc-user-attribute-idp-mapper", map[string]string{"claim": "email", "user.attribute": "email"}),
			mapper("first name", "oidc-user-attribute-idp-mapper", map[string]string{"claim": "given_name", "user.attribute": "firstName"}),
			mapper("last name", "oidc-user-attribute-idp-mapper", map[string]string{"claim": "family_name", "user.attribute": "lastName"}),
		}
		stored = map[string]string{"discovery_url": u, "client_id": in.ClientID, "issuer": cfg["issuer"]}
	case "saml":
		cfg, source, err := s.samlMetadata(ctx, in)
		if err != nil {
			return idp, nil, nil, err
		}
		cfg["syncMode"], cfg["principalType"] = "IMPORT", "SUBJECT"
		cfg["nameIDPolicyFormat"] = "urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress"
		cfg["postBindingResponse"], cfg["postBindingAuthnRequest"] = "true", "true"
		cfg["wantAssertionsSigned"], cfg["validateSignature"] = "true", "true"
		cfg["allowedClockSkew"] = "120"
		idp.Config = cfg
		attr := func(v, def string) string {
			if v == "" {
				return def
			}
			return v
		}
		email, first, last := attr(in.EmailAttribute, "email"), attr(in.FirstNameAttr, "firstName"), attr(in.LastNameAttr, "lastName")
		mappers = []keycloak.IdentityProviderMapper{
			mapper("email", "saml-user-attribute-idp-mapper", map[string]string{"attribute.name": email, "user.attribute": "email"}),
			mapper("first name", "saml-user-attribute-idp-mapper", map[string]string{"attribute.name": first, "user.attribute": "firstName"}),
			mapper("last name", "saml-user-attribute-idp-mapper", map[string]string{"attribute.name": last, "user.attribute": "lastName"}),
		}
		stored = source
		stored["idp_entity_id"], stored["email_attribute"] = cfg["idpEntityId"], email
		stored["first_name_attribute"], stored["last_name_attribute"] = first, last
	default:
		return idp, nil, nil, &store.InvalidError{Msg: "protocol must be oidc or saml"}
	}
	if in.GroupsClaim != nil && *in.GroupsClaim != "" {
		key := map[string]string{"oidc": "claim", "saml": "attribute.name"}[in.Protocol]
		groups := mapper("matura groups", in.Protocol+"-user-attribute-idp-mapper",
			map[string]string{key: *in.GroupsClaim, "user.attribute": ssoGroupsAttribute})
		groups.Config["syncMode"] = "FORCE" // at every sign-in; the others run at the first
		mappers = append(mappers, groups)
		stored[store.GroupsClaim] = *in.GroupsClaim
	}
	return idp, mappers, stored, nil
}

// ssoConnected answers the request, and says so, when the tenant has an SSO connection or that cannot be found out.
func (s *Server) ssoConnected(w http.ResponseWriter, r *http.Request, sc store.Scope, tid uuid.UUID) bool {
	switch _, err := s.store.GetSSO(r.Context(), sc, tid); {
	case errors.Is(err, store.ErrNotFound):
		return false
	case err != nil:
		s.fail(w, r, err)
	default:
		problem(w, http.StatusConflict, "conflict", "this tenant already has an SSO connection; delete it first")
	}
	return true
}

func (s *Server) createSSO(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in ssoIn
	if !decode(w, r, &in) {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.needKeycloak(w) {
		return
	}
	t, err := s.store.GetTenant(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if t.Kind != "company" {
		s.fail(w, r, &store.InvalidError{Msg: "single sign-on is for company tenants"})
		return
	}
	if s.ssoConnected(w, r, sc, tid) {
		return
	}
	if in.GroupsClaim != nil && *in.GroupsClaim != "" { // a new connection requires nothing yet
		s.ssoFail(w, r, store.ErrSSONotRequired)
		return
	}
	domains, err := s.store.ListDomains(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !slices.ContainsFunc(domains, func(d store.Domain) bool { return d.VerifiedAt != nil }) {
		s.fail(w, r, &store.InvalidError{Msg: "verify at least one email domain first (POST …/domains)"})
		return
	}
	if in.DisplayName == "" {
		in.DisplayName = t.Name
	}
	alias := ssoAlias(t.Slug)
	if social.Reserved(alias) { // never, while the prefix stays: the social providers' aliases are not for tenants
		s.fail(w, r, &store.InvalidError{Msg: "this organisation's address name cannot be used for single sign-on"})
		return
	}
	idp, mappers, cfg, err := s.identityProvider(r.Context(), alias, in)
	var inv *store.InvalidError
	switch {
	case errors.As(err, &inv):
		s.fail(w, r, err)
		return
	case errors.Is(err, keycloak.ErrNotFound) || isBadRequest(err):
		problem(w, http.StatusUnprocessableEntity, "invalid", unreadableMetadata)
		return
	case err != nil:
		s.kcFail(w, r, err)
		return
	}
	var sealed []byte
	if in.ClientSecret != "" && in.Protocol == "oidc" {
		if sealed, err = s.store.ForTenant(s.keys, tid).Seal([]byte(in.ClientSecret), store.SSOAAD(tid)); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	// From here on one request at a time, so that none changes or removes the identity provider another one is
	// connecting. Nothing being connected, a provider Keycloak has under this alias was left by a request that did not
	// finish, and is brought to these settings.
	release, err := s.store.LockSSOSetup(r.Context(), tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer release()
	if s.ssoConnected(w, r, sc, tid) {
		return
	}
	if err := s.kc.PutIdentityProvider(r.Context(), idp, mappers); err != nil {
		s.kcFail(w, r, err)
		return
	}
	c, err := s.store.CreateSSO(r.Context(), sc, store.SSOConnection{TenantID: tid, Alias: alias, Protocol: in.Protocol,
		DisplayName: in.DisplayName, Config: cfg, SealedSecret: sealed, DefaultTenantRole: in.DefaultTenantRole,
		CertificateExpiresAt: certificateExpiry(idp.Config)})
	if err != nil {
		if derr := s.kc.DeleteIdentityProvider(context.WithoutCancel(r.Context()), alias); derr != nil {
			s.log.ErrorContext(r.Context(), "removing identity provider after a failed save", "alias", alias, "err", derr)
		}
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.toSSOOut(c))
}

func isBadRequest(err error) bool {
	var kerr *keycloak.Error
	return errors.As(err, &kerr) && kerr.Status == http.StatusBadRequest
}

func (s *Server) deleteSSO(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.needKeycloak(w) {
		return
	}
	c, err := s.store.GetSSO(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.kc.DeleteIdentityProvider(r.Context(), c.Alias); err != nil {
		s.kcFail(w, r, err)
		return
	}
	if err := s.store.DeleteSSO(r.Context(), sc, tid); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// discoverSSO is home-realm discovery (public): for an address in a verified domain of a tenant with SSO it returns
// the Keycloak identity provider alias to pass as kc_idp_hint.
func (s *Server) discoverSSO(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if !strings.Contains(email, "@") || len(email) > 320 {
		problem(w, http.StatusBadRequest, "bad-request", "email must be an email address")
		return
	}
	d, err := s.store.DiscoverSSO(r.Context(), email)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"sso": false})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"sso": true, "idp_hint": d.Alias, "tenant": d.TenantSlug})
}
