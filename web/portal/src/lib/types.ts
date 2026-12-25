// SPDX-License-Identifier: Apache-2.0
// Shapes of maturad's API responses (api/openapi.yaml).

export type TenantRole = "owner" | "admin" | "member";
export const TENANT_ROLES: TenantRole[] = ["owner", "admin", "member"];

export interface User {
  id: string;
  email: string | null;
  email_verified: boolean;
  display_name: string | null;
  locale: string | null;
  kind: string;
  status: string;
  version: number;
  updated_at: string;
}

export interface Me {
  user: User;
  operator: boolean;
  /** The account holds the operator role, and this sign-in shows no second factor: it gets no operator access. */
  operator_second_factor_required?: boolean;
  /** Who may create organisations here (MATURA_TENANT_SIGNUP). */
  tenant_signup?: "open" | "operators";
  /** Whether this person may create an organisation now (people who joined only by sign-up links may not). */
  can_create_tenant?: boolean;
}

export interface Tenant {
  id: string;
  slug: string;
  name: string;
  kind: string;
  status: string;
  plan: string | null;
  data_mode_default: string;
  /** Why it is suspended or pending deletion; only operators are told. */
  status_reason?: string;
  purge_after?: string | null;
  /** Operators' read-only access: with an owner's approval, without one, or not at all. */
  support_access?: SupportPolicy;
  /** An operator created it and its owner has not accepted the invitation yet. */
  awaiting_owner?: boolean;
  /** How access to apps works here: owners and admins only (docs/review/2026-11-30-portals-roles-linking.md §2.5). */
  access?: TenantAccess;
  version: number;
  created_at: string;
  updated_at: string;
}

export type SupportPolicy = "approval" | "allowed" | "off";

/** What an owner can do with a support access request. */
export type SupportDecision = "approve" | "deny" | "revoke";

/** An operator's request for read-only access to a tenant's admin views (spec §5.3). */
export interface SupportAccess {
  id: string;
  tenant_id: string;
  operator_id: string;
  operator_email: string | null;
  reason: string;
  duration_minutes: number;
  state: "pending" | "active" | "expired" | "denied" | "revoked" | "ended";
  auto_approved: boolean;
  requested_at: string;
  decided_by: string | null;
  decided_at: string | null;
  starts_at: string | null;
  expires_at: string | null;
  ended_by: string | null;
  ended_at: string | null;
  last_used_at: string | null;
  uses: number;
}

export interface MyTenant extends Tenant {
  tenant_role: TenantRole;
  /** The organisation an app token was last issued for, or that was last joined. */
  last_used?: boolean;
  /** Where its members land: Matura's portal for it, or its own. */
  portal?: PortalPlace;
}

export interface Workspace {
  id: string;
  tenant_id: string;
  name: string;
  status: string;
  is_default: boolean;
  version: number;
  updated_at: string;
}

export interface Member {
  tenant_id: string;
  user_id: string;
  tenant_role: TenantRole;
  status: string;
  joined_at: string;
  version: number;
  updated_at: string;
  email?: string | null;
  display_name?: string | null;
  /** "signup": the person joined through a sign-up link. */
  source?: "other" | "signup";
  signup_link_id?: string | null;
}

export interface PermissionDef {
  name: string;
  description?: string;
}

export interface App {
  id: string;
  slug: string;
  name: string;
  client_id: string;
  status: string;
  version: number;
  manifest: {
    slug: string;
    name: string;
    permissions?: PermissionDef[];
    default_role: string;
    owner_role?: string;
    auth?: { public_client?: boolean };
    /** How the data of the database "main" is kept; every field is absent for an app without one. */
    tenancy?: { modes?: string[]; managers?: string[]; default?: { mode: string; manager: string } };
    services?: { name: string; kind: string; modes?: string[] }[];
    /** What the app holds per Postgres service and who deletes it (ADR 0012); absent when it has not declared it. */
    data?: AppDataMap;
    /** How the launcher opens the app. */
    launch?: AppLaunch;
    /** How the app says it joins Matura (ADR 0011); absent when it has not said. */
    integration?: { profile: IntegrationProfile };
    /** Where the app's events go; applying the manifest makes the endpoint. */
    events?: { webhook_url?: string };
  };
}

export type IntegrationProfile = "gateway" | "oidc" | "directory" | "placement";

/** An app's declared profile in words, as maturad tells an organisation (GET /v1/tenants/{tid}/apps/{app}/data). */
export interface IntegrationInfo {
  profile: IntegrationProfile;
  label: string;
  /** What Matura guarantees for the profile. */
  line: string;
  /** What the app must do for the profile to hold. */
  needs: string;
  /** The guarantee ends at who gets in, unless the isolation level shows more. */
  door_only: boolean;
  caveat: string;
}

/** The manifest's `data` block, as maturad stores it (normalised); only what the portal shows. */
export interface AppDataMap {
  version: number;
  services: Record<string, { delete?: { by?: "app" | "matura" | "agent" }; tables?: unknown[]; shared?: unknown[]; files?: unknown[]; objects?: unknown[]; keys?: unknown[] }>;
  outside?: { what: string; who: string }[];
}

export interface AppLaunch {
  url?: string;
  description?: string;
  /** A data: URI (PNG, SVG or WebP), shown only in an <img>. */
  icon?: string;
}

/** An app of the launcher: one the person holds a role in (GET /v1/tenants/{tid}/launcher). */
export interface LauncherItem {
  app: string;
  name: string;
  description?: string;
  icon?: string;
  /** Where to open it in this organisation; launchable items only. Matura's launch address with a ticket
   * (`/v1/launch?t=…`) when the person's token names its sign-in session, else the app's own address. */
  url?: string;
  /** The app's own address, when `url` is Matura's launch address. */
  app_url?: string;
  roles: string[];
  launchable: boolean;
  state?: "ready" | "setting-up";
  reason?: "no-launch-url";
}

export type SignupLinkState = "active" | "expired" | "used-up" | "revoked";

export interface SignupLink {
  id: string;
  tenant_id: string;
  label: string;
  app_roles: InvitedRole[];
  /** The role collections it gives. */
  collections?: string[];
  grant_defaults: boolean;
  allowed_email_domains: string[];
  email_verification: "required" | "none";
  max_uses: number;
  used: number;
  expires_at: string;
  state: SignupLinkState;
  created_by: string | null;
  created_by_email: string | null;
  revoked_at: string | null;
  /** People who joined with it and are still plain members by it. */
  members: number;
  version: number;
  created_at: string;
  /** The join page's address, while the link works. */
  url?: string;
}

export interface SignupLinkList {
  allowed: boolean;
  unverified_allowed: boolean;
  max_uses: number;
  items: SignupLink[];
  next_cursor?: string | null;
}

export interface NewSignupLink {
  label: string;
  expires_in?: number;
  expires_at?: string;
  max_uses: number;
  app_roles: InvitedRole[];
  collections?: string[];
  grant_defaults: boolean;
  allowed_email_domains: string[];
  email_verification: "required";
}

/** What the join page shows before sign-in (GET /signup/preview). */
export interface SignupPreview {
  tenant_name: string;
  email_verification: "required" | "none";
  allowed_email_domains: string[];
  social: ("google" | "github")[];
  registration: boolean;
}

export interface SignupJoin {
  membership: Member;
  tenant: { id: string; slug: string; name: string };
  joined: boolean;
}

/** The signed-in person's second factors (GET /v1/me/mfa). */
export interface MyMFA {
  factors: { id: string; type: string; label: string; created_at: string }[];
  configured: boolean;
  required: boolean;
  required_by: string[];
}

export interface Placement {
  mode: string;
  manager: string;
  state: string;
  location_label: string | null;
}

export interface TenantApp {
  tenant_id: string;
  app_id: string;
  app: string;
  status: string;
  version: number;
  placement?: Placement;
  /** How many roles people hold in it by a grant. */
  roles_granted?: number;
  /** What the choice made when enabling it gave (in that answer only). */
  default_role?: { mode: DefaultRoleChoice; role: string; collection_id: string; people: number; applying: boolean };
  /** The role everyone who joins gets by a role collection (for owners and admins). */
  everyone_role?: { role: string; collection_id: string; collection: string };
}

/** Who gets an app's default role when it is enabled, besides nobody. */
export type DefaultRoleChoice = "new_members" | "all_members";

export interface Role {
  app: string;
  name: string;
  description: string | null;
  permissions: string[];
  is_default: boolean;
  origin: "manifest" | "platform";
  edited: boolean;
  version: number;
}

export interface Grant {
  id: string;
  tenant_id: string;
  app_id: string;
  app: string;
  workspace_id: string | null;
  subject_type: string;
  subject_id: string;
  role: string;
  status: string;
  version: number;
  /** In the organisation's list of grants: when it was made, and why it is held (`direct`: by hand alone). */
  created_at?: string;
  sources?: GrantSource[];
  /** The rules before access only through roles probably made it: a guess, for the review after the change. */
  earlier_rule?: "default" | "admin";
}

export interface InvitedRole {
  app: string;
  role: string;
  workspace_id?: string;
}

export type InvitationState = "pending" | "accepted" | "revoked" | "expired";

export interface Invitation {
  id: string;
  tenant_id: string;
  email: string;
  tenant_role: TenantRole;
  app_roles: InvitedRole[];
  /** The role collections it gives at acceptance. */
  collections?: string[];
  delivery: string;
  deliver_to: string | null;
  expires_at: string;
  state: InvitationState;
  invited_by: string | null;
  accepted_by: string | null;
  accepted_at: string | null;
  sent_count: number;
  version: number;
  created_at: string;
  accept_url?: string;
}

export interface Items<T> {
  items: T[];
  /** More follow: pass it back as `cursor` (the list convention of /v1; lib/endpoints.ts everyPage). */
  next_cursor?: string | null;
}

/** A page of a list, with how many the filters match when `count=true` asked for it. */
export interface Counted<T> extends Items<T> {
  count?: number;
}

export interface InvitationPage extends Counted<Invitation> {
  /** How many of each state the other filters match; with the count. */
  states?: Record<InvitationState, number>;
}

interface PageQuery {
  limit?: string;
  cursor?: string;
  count?: "true" | "";
}

export interface MemberQuery extends PageQuery {
  /** Part of the name or email address. */
  q?: string;
  role?: string;
  status?: string;
  source?: string;
  /** Only these people: at most 100 ids, with commas between them. */
  user_id?: string;
}

export interface GrantQuery extends PageQuery {
  app?: string;
  /** Only what these people hold: at most 100 ids, with commas between them. */
  user_id?: string;
  earlier_rule?: "default" | "admin";
}

export interface InvitationQuery extends PageQuery {
  q?: string;
  state?: string;
  expires_before?: string;
}

export interface Agent {
  id: string;
  tenant_id: string;
  kind: "service" | "agent";
  name: string;
  description: string | null;
  owner_id: string | null;
  client_id: string;
  status: "active" | "deactivated";
  expires_at: string | null;
  secret_rotated_at: string;
  /** required: a person allows it before it acts for them. */
  consent?: "implicit" | "required";
  /** To within five minutes; null: none since maturad records it. */
  last_token_at?: string | null;
  version: number;
  created_by: string | null;
  created_at: string;
  updated_at: string;
  grants: Grant[];
}

export interface AgentWithSecret extends Agent {
  client_secret: string;
  token_endpoint?: string;
}

export interface AuditEvent {
  id: number;
  tenant_id: string | null;
  seq: number;
  time: string;
  actor: { kind: string; id: string | null; email: string; on_behalf_of?: string; via?: { kind: string } };
  action: string;
  target: string;
  request_id: string;
  ip: string;
  user_agent: string;
  data: unknown;
  prev_hash: string;
  hash: string;
  redacted?: boolean;
}

/** What the ids in a page of events are called now, by id (an app's by its slug). An id that has no name is left out. */
export type AuditNames = Partial<Record<"users" | "agents" | "apps" | "workspaces" | "collections" | "tenants", Record<string, string>>>;

export interface AuditPage {
  items: AuditEvent[];
  names?: AuditNames;
  next_cursor: string | null;
}

/** What narrows a list of audit events; empty strings narrow nothing. from and to are RFC 3339, to exclusive. */
export interface AuditFilter {
  actor: string;
  /** Starts of actions, separated by commas; an event matches any of them. */
  action: string;
  from: string;
  to: string;
  /** "assistant": only changes made through the in-product assistant. */
  via?: string;
  /** "refused": only what was refused. */
  outcome?: "refused";
}

/** A destination the audit log streams to (spec §13.3). */
export interface AuditSink {
  id: string;
  url: string;
  secret?: string; // only when created
  status: "active" | "failing" | "disabled";
  cursor: number;
  attempts: number;
  next_attempt_at: string;
  last_status: number | null;
  last_error: string | null;
  delivered: number;
  created_at: string;
}

export interface AuditVerification {
  ok: boolean;
  events: number;
  anchor_seq: number;
  anchor_hash: string;
  head_seq: number;
  head_hash: string;
  first_break: { seq: number; reason: string } | null;
  /** False when the check did not reach the end of the chain: nothing is known to be broken. */
  complete?: boolean;
  verified_seq?: number;
}

export interface ScimToken {
  id: string;
  tenant_id: string;
  name: string;
  prefix: string;
  created_by?: string | null;
  created_at: string;
  expires_at?: string | null;
  last_used_at?: string | null;
}

export interface ScimTokenList {
  items: ScimToken[];
  scim_base_url: string;
}

export interface ScimTokenWithSecret extends ScimToken {
  token: string;
  scim_base_url: string;
}

export interface GroupMapping {
  id: string;
  tenant_id: string;
  group: string;
  app?: string;
  role?: string;
  /** Set instead of app and role when the group is given a role collection. */
  collection_id?: string;
  collection?: string;
  version: number;
  created_at: string;
}

/** GET …/domains in full: `sso` is absent from a maturad older than the portal. */
export interface DomainsState {
  items: Domain[];
  sso?: { connected: boolean; sso_only: boolean };
}

export interface Domain {
  tenant_id: string;
  domain: string;
  verified: boolean;
  verified_at: string | null;
  last_checked_at: string | null;
  last_error: string | null;
  record_name: string;
  record_value: string;
  version: number;
  created_at: string;
}

export type SSOProtocol = "oidc" | "saml";

export interface SSOConnection {
  tenant_id: string;
  alias: string;
  protocol: SSOProtocol;
  display_name: string;
  /** For SAML metadata uploaded as a file: metadata_source "file", metadata_sha256 and metadata_uploaded_at. */
  config: Record<string, string>;
  /** From GET, when config has a groups_claim: the groups that arrived at people's last sign-ins. */
  sign_in_groups?: { people: number; groups: { name: string; people: number }[]; more: boolean };
  default_tenant_role: TenantRole;
  /** SAML: when the identity provider's signing certificate stops being valid. */
  certificate_expires_at?: string | null;
  version: number;
  created_at: string;
  updated_at: string;
  /** Addresses in the verified domains can sign in only through this connection. */
  sso_only: boolean;
  /** Whether signing in through it makes a person a member. */
  jit_provisioning: "on" | "off";
  idp_hint: string;
  redirect_uri: string;
  entity_id?: string;
  metadata_url?: string;
  has_client_secret: boolean;
}

export interface SSOInput {
  protocol: SSOProtocol;
  display_name: string;
  discovery_url?: string;
  client_id?: string;
  client_secret?: string;
  metadata_url?: string;
  /** The SAML metadata itself, in place of metadata_url. */
  metadata_xml?: string;
  default_tenant_role?: TenantRole;
  /** The claim or attribute with people's groups; empty for none. */
  groups_claim?: string;
}

/** A tenant's security settings (spec §13.4). version 0: none was ever set. */
export interface SecurityPolicy {
  tenant_id: string;
  require_mfa: boolean;
  session_max_age: number | null; // seconds; null: installation default
  idle_timeout: number | null; // seconds; null: installation default
  allowed_email_domains: string[];
  ip_allowlist: string[];
  /** Absent from a server older than API keys. */
  api_keys?: "on" | "off";
  api_key_max_days?: number | null; // null: 365
  /** Whether members may connect outside programs; absent from a server older than them. */
  outside_clients?: "on" | "off";
  version: number;
  updated_at: string | null;
}

/** A policy as PUT takes it: the whole of it. */
export type SecurityPolicyBody = Pick<SecurityPolicy, "require_mfa" | "session_max_age" | "idle_timeout" | "allowed_email_domains" | "ip_allowlist" | "api_keys" | "api_key_max_days" | "outside_clients">;

/** A Keycloak session of a member (spec §16.3). */
export interface Session {
  id: string;
  ip_address: string;
  started_at: string;
  last_access_at: string;
  remember_me: boolean;
  clients: string[] | null;
}

export interface Limits {
  max_members?: number; // missing or negative: no limit
  max_workspaces?: number;
  max_agents?: number;
  max_invitations_per_day?: number; // missing: the installation's
  apps?: string[]; // missing or containing "*": every app
  features?: Record<string, boolean>;
}

export interface Entitlements {
  tenant_id: string;
  plan: { id: string; name: string } | null;
  limits: Limits; // the plan's with the tenant's overrides applied
  overrides: (Limits & Record<string, unknown>) | null;
  usage: {
    members: number;
    workspaces: number;
    agents: number;
    apps: string[];
    meters: { meter: string; period: string; used: number; limit: number | null; hard: boolean }[];
  };
}

export interface MeterUse {
  meter: string; // <app>.<name>
  app: string;
  name: string;
  used: number;
}

/** GET /v1/tenants/{tid}/usage: newest month first, only those with a counter. */
export interface UsageHistory {
  months: { start: string; meters: MeterUse[] }[];
  totals: MeterUse[]; // counted without a period
  apps: Record<string, string>; // names by slug
}

// --- an organisation's portal, role collections and sign-in methods (docs/review/2026-11-30-portals-roles-linking.md)

/** Where an organisation's members land. */
export interface PortalPlace {
  mode: "builtin" | "external";
  url: string;
}

/** GET /v1/tenants/{tid}/portal. Members read the address and the branding; owners and admins the rest. */
export interface TenantPortal {
  tenant_id: string;
  mode: "builtin" | "external";
  /** The built-in portal's address, …/portal/o/<slug>. */
  address: string;
  /** A data: URI; show it only in an <img>. */
  logo: string | null;
  /** #rrggbb */
  accent: string | null;
  welcome: string | null;
  support_url: string | null;
  external_url?: string | null;
  redirect_uris?: string[];
  post_logout_redirect_uris?: string[];
  origins?: string[];
  client_id?: string | null;
  client?: "public" | "confidential" | null;
  connected?: boolean;
  send_members: boolean;
  /** The installation and the plan let the organisation connect a portal of its own. */
  allowed?: boolean;
  version: number;
  updated_at?: string | null;
  /** What to paste into the organisation's own portal, in the answer that connected it. */
  connection?: PortalConnection;
}

/** PUT /v1/tenants/{tid}/portal: what is left out keeps its value; null clears it. */
export interface TenantPortalUpdate {
  mode?: "builtin" | "external";
  logo?: string | null;
  accent?: string | null;
  welcome?: string | null;
  support_url?: string | null;
  external_url?: string | null;
  redirect_uris?: string[];
  post_logout_redirect_uris?: string[];
  client?: "public" | "confidential";
  send_members?: boolean;
}

/** What an organisation's own portal is configured with; the secret only in the answer that made it. */
export interface PortalConnection {
  issuer: string;
  api_url: string;
  organisation: string;
  client_id: string;
  client_secret?: string;
}

/** GET /v1/portal/{org}: the Portal API's organisation, for one of its members. */
export interface PortalInfo {
  organisation: {
    id: string;
    slug: string;
    name: string;
    logo: string | null;
    accent: string | null;
    welcome: string | null;
    support_url: string | null;
  };
  me: { id: string; name: string | null; email: string | null; tenant_role: TenantRole };
  portal: PortalPlace;
  links: { account: string; organisations: string; manage?: string };
}

/** GET /v1/portal/{org}/apps: an app the member may open. */
export interface PortalApp {
  app: string;
  name: string;
  description?: string;
  icon?: string;
  url?: string;
  /** The app's own address, when `url` is Matura's launch address. */
  app_url?: string;
  roles: string[];
  state: "ready" | "setting-up";
  /** How the app keeps organisations apart, in a line for the tile (absent when it could not be read). */
  isolation?: IsolationShort;
}

export type IsolationLevelName = "not_declared" | "door_only" | "verified_by_probes" | "database_enforced" | "separate_storage";

/** The isolation level in a line short enough for a tile. */
export interface IsolationShort {
  level: IsolationLevelName;
  label: string;
  short: string;
}

/** How an app keeps organisations apart, as an organisation is shown it (docs/guide/isolation-levels.md). */
export interface IsolationPublic extends IsolationShort {
  line: string;
  /** The date of the evidence the level rests on; null for the two lowest levels. */
  checked_at: string | null;
  /** A test from outside counts, and the database check counts: an app can hold both. */
  probes: boolean;
  database: boolean;
  /** What the level does not cover, always listed. */
  not_covered: string[];
  /** What fell back, and why. */
  notes: string[];
}

/** How access to apps works in an organisation (§2.5): changed_at is null until it moved to access only through roles. */
export interface TenantAccess {
  changed_at: string | null;
  admins_granted: number;
  to_review: number;
  /** When an owner or admin chose to keep them all; null until then. */
  reviewed_at: string | null;
}

export interface RoleCollectionItem {
  app: string;
  role: string;
  workspace_id?: string | null;
  /** The app's owner role, or a role holding "*". */
  full_access?: boolean;
}

export interface RoleCollection {
  id: string;
  tenant_id: string;
  name: string;
  description: string;
  on_join: boolean;
  state: "ready" | "applying";
  items: RoleCollectionItem[];
  people: number;
  groups: number;
  version: number;
  created_by?: string | null;
  created_at: string;
  updated_at?: string;
}

export interface NewRoleCollection {
  name: string;
  description?: string;
  on_join?: boolean;
  items?: RoleCollectionItem[];
}

export type RoleCollectionPatch = Partial<Pick<RoleCollection, "name" | "description" | "on_join" | "items">>;

export interface RoleCollectionAssignment {
  id: string;
  collection_id: string;
  subject: "user" | "group";
  user_id?: string;
  email?: string | null;
  display_name?: string | null;
  group?: string;
  source: "manual" | "invitation" | "signup_link" | "directory";
  /** A member who holds it through a group: `id` is the group's assignment, so it cannot be taken from them alone. */
  through_group?: boolean;
  created_by?: string | null;
  created_at: string;
}

/** Why a role is held. */
export interface GrantSource {
  kind: "direct" | "collection" | "directory" | "owner";
  collection_id?: string;
  collection?: string;
  group?: string;
}

/** GET /v1/tenants/{tid}/members/{uid}/access */
export interface MemberAccess {
  user_id: string;
  collections: { id: string; name: string; assignment_id?: string; groups?: string[] }[];
  apps: {
    app: string;
    name: string;
    roles: { role: string; workspace_id: string | null; grant_id?: string; sources: GrantSource[] }[];
  }[];
}

/** POST /v1/tenants/{tid}/grants:revoke */
export interface GrantsRevoked {
  revoked: string[];
  refused: { id: string; reason: "not-found" | "collection" | "directory"; collection?: string }[];
}

/** GET /v1/me/identities: the person's sign-in methods. */
export interface MyIdentities {
  password: boolean;
  passkeys: number;
  providers: {
    alias: "google" | "github";
    name: string;
    linked: boolean;
    enabled: boolean;
    username?: string;
    since?: string;
    can_unlink: boolean;
    reason?: "last-sign-in-method";
  }[];
  organisation_sso: { organisation_id: string; organisation: string; linked: boolean }[];
  can_link: boolean;
  reason?: "sso-only";
}

/** What an app asks the person to approve for an agent, and what became of it. */
export interface Approval {
  id: string;
  tenant_id: string;
  tenant_name: string;
  app: string;
  app_name: string;
  agent_id: string;
  agent_name: string;
  agent_kind: "service" | "agent";
  permission: string;
  /** The app's words. */
  summary: string;
  /** `expired` with `decided_at`: approved, and not used in time. */
  state: "pending" | "approved" | "refused" | "expired" | "used";
  created_at: string;
  expires_at: string;
  decided_at: string | null;
  used_at: string | null;
}
