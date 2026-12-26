// SPDX-License-Identifier: Apache-2.0
// One function per API call the portal makes. Paths follow api/openapi.yaml.
import type { ApiClient } from "./api";
import type {
  Agent,
  DefaultRoleChoice,
  Domain,
  DomainsState,
  Entitlements,
  SSOConnection,
  SSOInput,
  Session,
  SecurityPolicy,
  SecurityPolicyBody,
  AgentWithSecret,
  App,
  AuditFilter,
  AuditPage,
  AuditSink,
  AuditVerification,
  GroupMapping,
  ScimTokenList,
  ScimTokenWithSecret,
  Counted,
  Grant,
  GrantQuery,
  Invitation,
  InvitationPage,
  InvitationQuery,
  InvitedRole,
  Items,
  LauncherItem,
  Me,
  MyMFA,
  NewSignupLink,
  SignupJoin,
  SignupLink,
  SignupLinkList,
  SignupPreview,
  Member,
  MemberQuery,
  MyTenant,
  Role,
  SupportAccess,
  SupportDecision,
  SupportPolicy,
  Tenant,
  TenantAccess,
  TenantApp,
  TenantRole,
  Workspace,
  GrantsRevoked,
  MemberAccess,
  MyIdentities,
  NewRoleCollection,
  PortalApp,
  PortalInfo,
  PortalConnection,
  RoleCollection,
  RoleCollectionAssignment,
  RoleCollectionPatch,
  TenantPortal,
  TenantPortalUpdate,
} from "./types";

const t = (tid: string) => `/v1/tenants/${encodeURIComponent(tid)}`;
/** The parameters that have a value. */
export const query = (q: object) => new URLSearchParams(Object.entries(q).filter(([, v]) => v) as [string, string][]);
const items = <T>(p: Promise<Items<T>>) => p.then((r) => r.items);

/** The page size the portal asks for: the most a list of /v1 gives at once. */
export const PAGE = 1000;

/**
 * Every item of a list of /v1 that is short in any organisation (its plan bounds it), following `next_cursor` a page at a time (the list convention: a list answers
 * `next_cursor` only when it left items out), so that no list the portal shows is cut without a sign. The first page's
 * other fields come with it.
 */
export async function everyPage<T, P extends { items: T[]; next_cursor?: string | null } = Items<T> & { next_cursor?: string | null }>(
  api: ApiClient,
  path: string,
  q: Record<string, string> = {},
): Promise<P> {
  let first: P | undefined;
  const all: T[] = [];
  let cursor = "";
  for (let n = 0; n < 1000; n++) {
    const p = query({ ...q, limit: String(PAGE), cursor });
    const page = await api.get<P>(`${path}?${p}`);
    first ??= page;
    all.push(...(page.items ?? []));
    if (!page.next_cursor || page.next_cursor === cursor) return { ...first, items: all, next_cursor: null };
    cursor = page.next_cursor;
  }
  throw new Error(`${path} does not end`);
}
const every = <T>(api: ApiClient, path: string, q?: Record<string, string>) => everyPage<T>(api, path, q).then((r) => r.items);

export function endpoints(api: ApiClient) {
  return {
    /** The client itself, for the operator area's calls (operator/api.ts), which load with that area. */
    client: api,
    me: () => api.get<Me>("/v1/me"),
    myTenants: () => items(api.get<Items<MyTenant>>("/v1/me/tenants")),

    createTenant: (name: string, slug: string) => api.post<Tenant>("/v1/tenants", { name, slug }),
    tenant: (tid: string) => api.get<Tenant>(t(tid)),
    renameTenant: (tid: string, name: string, version: number) => api.patch<Tenant>(t(tid), { name }, version),

    entitlements: (tid: string) => api.get<Entitlements>(`${t(tid)}/entitlements`),
    deleteTenant: (tid: string, version: number) => api.request<Tenant>("DELETE", t(tid), { version }),
    restoreTenant: (tid: string) => api.post<Tenant>(`${t(tid)}:restore`),
    /** "Keep all" on the review after the change to access only through roles. */
    keepAccess: (tid: string) => api.post<TenantAccess>(`${t(tid)}/access:keep`),

    // support access, the organisation's side: every request, its owners' answers and the setting
    supportAccess: (tid: string) => every<SupportAccess>(api, `${t(tid)}/support-access`),
    decideSupport: (tid: string, id: string, action: SupportDecision) =>
      api.post<SupportAccess>(`${t(tid)}/support-access/${id}:${action}`),
    setSupportPolicy: (tid: string, support_access: SupportPolicy, version: number) =>
      api.patch<Tenant>(t(tid), { support_access }, version),

    // support access, the operator's side: what they asked of this tenant (every operator's requests), and ending it
    operatorSupport: (tid: string) => every<SupportAccess>(api, `/admin/v1/tenants/${encodeURIComponent(tid)}/support-access`),
    endSupport: (tid: string, id: string) =>
      api.post<SupportAccess>(`/admin/v1/tenants/${encodeURIComponent(tid)}/support-access/${id}:end`),

    // lists as long as the organisation is large: a page at a time, narrowed by the server
    members: (tid: string, q: MemberQuery) => api.get<Counted<Member>>(`${t(tid)}/members?${query(q)}`),
    setMemberRole: (tid: string, uid: string, tenant_role: TenantRole) =>
      api.patch<Member>(`${t(tid)}/members/${uid}`, { tenant_role }),
    removeMember: (tid: string, uid: string) => api.del(`${t(tid)}/members/${uid}`),
    setMemberStatus: (tid: string, uid: string, status: "active" | "deactivated") => api.patch<Member>(`${t(tid)}/members/${uid}`, { status }),
    memberSessions: (tid: string, uid: string) => items(api.get<Items<Session>>(`${t(tid)}/members/${uid}/sessions`)),
    signOutMember: (tid: string, uid: string) => api.post<void>(`${t(tid)}/members/${uid}:sign-out`),
    resetMemberMFA: (tid: string, uid: string) => api.post<{ removed: number }>(`${t(tid)}/members/${uid}:reset-mfa`),

    invitations: (tid: string, q: InvitationQuery) => api.get<InvitationPage>(`${t(tid)}/invitations?${query(q)}`),
    invite: (tid: string, body: { email: string; tenant_role: TenantRole; app_roles: InvitedRole[]; collections?: string[] }) =>
      api.post<Invitation>(`${t(tid)}/invitations`, { ...body, delivery: "link" }),
    resendInvitation: (tid: string, id: string) => api.post<Invitation>(`${t(tid)}/invitations/${id}:resend`),
    revokeInvitation: (tid: string, id: string) => api.del(`${t(tid)}/invitations/${id}`),

    myMFA: () => api.get<MyMFA>("/v1/me/mfa"),

    launcher: (tid: string) => items(api.get<Items<LauncherItem>>(`${t(tid)}/launcher`)),

    signupLinks: (tid: string) => everyPage<SignupLink, SignupLinkList>(api, `${t(tid)}/signup-links`),
    createSignupLink: (tid: string, body: NewSignupLink) => api.post<SignupLink>(`${t(tid)}/signup-links`, body),
    revokeSignupLink: (tid: string, id: string, removeMembers = false) =>
      api.request<{ removed: number }>("DELETE", `${t(tid)}/signup-links/${id}${removeMembers ? "?remove_members=true" : ""}`),
    /** The join page's preview, once signed in (before sign-in the page asks without the client: fetchSignupPreview). */
    signupPreview: (code: string) => api.get<SignupPreview>(`/signup/preview?${query({ code })}`),
    joinSignup: (code: string) => api.post<SignupJoin>("/v1/signup:join", { code }),
    /** Operators: an organisation's sign-up links and the members who came by one, counted. */
    adminSignupCounts: (tid: string) =>
      api.get<{ active_links: number; members: number }>(`/admin/v1/tenants/${encodeURIComponent(tid)}/signup-links`),

    apps: () => items(api.get<Items<App>>("/v1/apps")),
    tenantApps: (tid: string) => items(api.get<Items<TenantApp>>(`${t(tid)}/apps`)),
    enableApp: (tid: string, app: string, body?: { default_role: DefaultRoleChoice }) => api.put<TenantApp>(`${t(tid)}/apps/${encodeURIComponent(app)}`, body),
    disableApp: (tid: string, app: string) => api.del(`${t(tid)}/apps/${encodeURIComponent(app)}`),

    grants: (tid: string, q: GrantQuery) => api.get<Items<Grant>>(`${t(tid)}/grants?${query(q)}`),
    grant: (tid: string, body: { app: string; user_id: string; role: string; workspace_id?: string }) =>
      api.post<Grant>(`${t(tid)}/grants`, body),
    revokeGrant: (tid: string, id: string) => api.del(`${t(tid)}/grants/${id}`),

    workspaces: (tid: string) => every<Workspace>(api, `${t(tid)}/workspaces`),
    createWorkspace: (tid: string, name: string) => api.post<Workspace>(`${t(tid)}/workspaces`, { name }),
    renameWorkspace: (tid: string, wid: string, name: string) =>
      api.patch<Workspace>(`${t(tid)}/workspaces/${wid}`, { name }),
    setWorkspaceStatus: (tid: string, wid: string, status: "active" | "archived") =>
      api.patch<Workspace>(`${t(tid)}/workspaces/${wid}`, { status }),

    roles: (app: string) => items(api.get<Items<Role>>(`/v1/apps/${encodeURIComponent(app)}/roles`)),

    agents: (tid: string) => every<Agent>(api, `${t(tid)}/agents`),
    createAgent: (
      tid: string,
      body: { kind: "service" | "agent"; name: string; description?: string; expires_at?: string; grants?: { app: string; role: string }[] },
    ) => api.post<AgentWithSecret>(`${t(tid)}/agents`, body),
    setAgentStatus: (tid: string, id: string, status: "active" | "deactivated", version: number) =>
      api.patch<Agent>(`${t(tid)}/agents/${id}`, { status }, version),
    rotateAgentSecret: (tid: string, id: string) => api.post<AgentWithSecret>(`${t(tid)}/agents/${id}:rotate-secret`),
    deleteAgent: (tid: string, id: string) => api.del(`${t(tid)}/agents/${id}`),

    audit: (tid: string, q: Partial<AuditFilter> & { cursor?: string; limit?: string }) => api.get<AuditPage>(`${t(tid)}/audit?${query({ limit: "50", include: "names", ...q })}`),
    /** The chain's events of the range as NDJSON, oldest first. */
    exportAudit: (tid: string, range: { from: string; to: string }) => {
      const p = query(range);
      return api.download(`${t(tid)}/audit/export${p.size ? `?${p}` : ""}`);
    },
    auditSinks: (tid: string) => items(api.get<Items<AuditSink>>(`${t(tid)}/audit/sinks`)),
    createAuditSink: (tid: string, url: string, backfill: boolean) => api.post<AuditSink>(`${t(tid)}/audit/sinks`, { url, backfill }),
    setAuditSinkStatus: (tid: string, id: string, status: "active" | "disabled") => api.patch<AuditSink>(`${t(tid)}/audit/sinks/${id}`, { status }),
    deleteAuditSink: (tid: string, id: string) => api.del(`${t(tid)}/audit/sinks/${id}`),
    verifyAudit: (tid: string) => api.get<AuditVerification>(`${t(tid)}/audit:verify?full=true`),

    scimTokens: (tid: string) => api.get<ScimTokenList>(`${t(tid)}/scim/tokens`),
    createScimToken: (tid: string, name: string) => api.post<ScimTokenWithSecret>(`${t(tid)}/scim/tokens`, { name }),
    revokeScimToken: (tid: string, id: string) => api.del(`${t(tid)}/scim/tokens/${id}`),
    groupMappings: (tid: string) => items(api.get<Items<GroupMapping>>(`${t(tid)}/scim/group-mappings`)),
    createGroupMapping: (tid: string, body: { group: string } & ({ app: string; role: string } | { collection_id: string })) =>
      api.post<GroupMapping>(`${t(tid)}/scim/group-mappings`, body),
    deleteGroupMapping: (tid: string, id: string) => api.del(`${t(tid)}/scim/group-mappings/${id}`),

    domains: (tid: string) => items(api.get<Items<Domain>>(`${t(tid)}/domains`)),
    /** The domains and whether an identity provider is connected, without asking …/sso (404 while none is). */
    domainsState: (tid: string) => api.get<DomainsState>(`${t(tid)}/domains`),
    addDomain: (tid: string, domain: string) => api.post<Domain>(`${t(tid)}/domains`, { domain }),
    verifyDomain: (tid: string, domain: string) =>
      api.post<Domain>(`${t(tid)}/domains/${encodeURIComponent(domain)}:verify`),
    deleteDomain: (tid: string, domain: string) => api.del(`${t(tid)}/domains/${encodeURIComponent(domain)}`),
    sso: (tid: string) => api.get<SSOConnection>(`${t(tid)}/sso`),
    createSSO: (tid: string, body: SSOInput) => api.post<SSOConnection>(`${t(tid)}/sso`, body),
    deleteSSO: (tid: string) => api.del(`${t(tid)}/sso`),
    setSSOOnly: (tid: string, sso_only: boolean, version: number) => api.patch<SSOConnection>(`${t(tid)}/sso`, { sso_only }, version),

    // an organisation's portal (docs/review/2026-11-30-portals-roles-linking.md §1)
    portalSettings: (tid: string) => api.get<TenantPortal>(`${t(tid)}/portal`),
    putPortalSettings: (tid: string, body: TenantPortalUpdate, version: number) =>
      api.request<TenantPortal>("PUT", `${t(tid)}/portal`, { body, version }),
    rotatePortalSecret: (tid: string) => api.post<PortalConnection>(`${t(tid)}/portal:rotate-secret`),
    disconnectExternalPortal: (tid: string) => api.del(`${t(tid)}/portal/external`),
    /** The Portal API: org is the organisation's address name or id. */
    portal: (org: string) => api.get<PortalInfo>(`/v1/portal/${encodeURIComponent(org)}`),
    portalApps: (org: string) => items(api.get<Items<PortalApp>>(`/v1/portal/${encodeURIComponent(org)}/apps`)),

    // role collections (§2)
    roleCollections: (tid: string) => items(api.get<Items<RoleCollection>>(`${t(tid)}/role-collections`)),
    roleCollection: (tid: string, id: string) => api.get<RoleCollection>(`${t(tid)}/role-collections/${id}`),
    createRoleCollection: (tid: string, body: NewRoleCollection) => api.post<RoleCollection>(`${t(tid)}/role-collections`, body),
    updateRoleCollection: (tid: string, id: string, body: RoleCollectionPatch, version: number) =>
      api.patch<RoleCollection>(`${t(tid)}/role-collections/${id}`, body, version),
    deleteRoleCollection: (tid: string, id: string) => api.del(`${t(tid)}/role-collections/${id}`),
    collectionAssignments: (tid: string, id: string) =>
      every<RoleCollectionAssignment>(api, `${t(tid)}/role-collections/${id}/assignments`),
    assignRoleCollection: (tid: string, id: string, to: { user_id: string } | { group: string }) =>
      api.post<RoleCollectionAssignment>(`${t(tid)}/role-collections/${id}/assignments`, to),
    /** Several people or everyone in one request: all of them get it or, when it fails, nobody. */
    assignRoleCollectionMany: (tid: string, id: string, to: { user_ids: string[] } | { all_members: true }) =>
      api.post<{ assigned: number; already: number }>(`${t(tid)}/role-collections/${id}/assignments:bulk`, to),
    unassignRoleCollection: (tid: string, id: string, aid: string) => api.del(`${t(tid)}/role-collections/${id}/assignments/${aid}`),
    memberAccess: (tid: string, uid: string) => api.get<MemberAccess>(`${t(tid)}/members/${uid}/access`),
    revokeGrants: (tid: string, ids: string[]) => api.post<GrantsRevoked>(`${t(tid)}/grants:revoke`, { ids }),

    // sign-in methods (§3)
    myIdentities: () => api.get<MyIdentities>("/v1/me/identities"),
    syncMyIdentities: () => api.post<MyIdentities>("/v1/me/identities:sync"),
    unlinkMyIdentity: (alias: string) => api.del(`/v1/me/identities/${encodeURIComponent(alias)}`),

    securityPolicy: (tid: string) => api.get<SecurityPolicy>(`${t(tid)}/security-policy`),
    /** Replaces the whole policy; version 0 (none was ever set) is not checked by the server. */
    putSecurityPolicy: (tid: string, body: SecurityPolicyBody, version: number) =>
      api.request<SecurityPolicy>("PUT", `${t(tid)}/security-policy`, { body, version }),
  };
}

export type Endpoints = ReturnType<typeof endpoints>;
