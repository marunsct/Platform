// SPDX-License-Identifier: Apache-2.0
// The operator area's API calls (/admin/v1 and the tenant routes operators have operator scope on). They live here,
// not in lib/endpoints.ts, so that they load with the area.
import { useMemo } from "react";
import type { QueryClient, QueryKey } from "@tanstack/react-query";
import { useApp } from "../app/context";
import type { ApiClient } from "../lib/api";
import { query as params } from "../lib/endpoints";
import type { App, AuditFilter, AuditPage, AuditVerification, Entitlements, Invitation, IsolationLevelName, Limits, Role, SupportAccess, Tenant, User } from "../lib/types";

export type { Entitlements };

export interface Stats {
  tenants: Record<string, number>; // by status, plus "total"
  users: Record<string, number>;
  apps: { total: number; items: { app: string; status: string; tenants: number }[] };
  /** MATURA_OPERATOR_SECOND_FACTOR as it applies; absent from an older maturad. */
  operator_second_factor?: "required" | "off";
  /** Each social sign-in provider's state. */
  social?: Record<string, "on" | "off" | "realm-outdated" | "error">;
}

export interface TenantSummary extends Tenant {
  member_count: number;
}

export interface TenantList {
  items: TenantSummary[];
  next_cursor?: string; // present while more remain
}

export interface Plan {
  id: string;
  name: string;
  data_mode_required: string | null;
  data_mode_default: string;
  dedicated: boolean;
  limits: Limits & Record<string, unknown>; // keys the portal does not show are kept
}

/** A plan as PUT takes it: the whole of it, without its id. */
export type PlanBody = Partial<Omit<Plan, "id" | "limits">> & { limits: Record<string, unknown> };

export interface NewTenant {
  name: string;
  slug: string;
  kind: string;
  owner_email: string;
  plan?: string;
}

/** A credential for scripts. */
export interface OperatorToken {
  id: string;
  name: string;
  scopes: string[];
  /** Only in the reply that makes it. */
  secret?: string;
  created_at: string;
  expires_at: string;
  last_used_at: string | null;
  revoked_at: string | null;
}

/**
 * The links of the owner invitations made with a new tenant, by its id: each waits here, in memory only, until the
 * tenant's page has shown it (OwnerInvitation.tsx).
 */
export const ownerLinks = new Map<string, string>();

export interface UserDetail extends User {
  /** The organisations the user is a member of. */
  tenants: { id: string; slug: string; name: string; status: string }[];
}

export const USERS_PAGE = 50;

/** What applying a manifest did, or with a dry run would do. */
export interface ApplyResult {
  app: App;
  changed: boolean;
  created: boolean;
  dry_run: boolean;
  changes: { path: string; action: "added" | "changed" | "removed"; before?: unknown; after?: unknown; effect?: "deletion" | "erasure" | "integration" | "webhook" | "claims" | "logout" }[];
  roles: { name: string; action: "added" | "changed" | "removed" | "kept"; permissions: string[] }[];
  /** What happened to the app's Keycloak client, or with a dry run would happen. */
  client?: ClientResult;
  /** What happened to the app's webhook endpoint when the manifest names an address, or with a dry run would. */
  webhook?: WebhookResult;
}

export interface WebhookResult {
  state: "created" | "updated" | "unchanged" | "kept" | "failed";
  id?: string;
  url?: string;
  previous_url?: string;
  detail?: string;
  /** The endpoint's signing secret, told by the apply that made it only. */
  secret?: string;
}

export interface ClientResult {
  client_id: string;
  state: "created" | "updated" | "unchanged" | "unmanaged" | "refused" | "failed" | "not-configured";
  detail?: string;
  changes: ApplyResult["changes"];
  /** A confidential client's secret, told by the apply that made it only. */
  secret?: string;
}

export interface AppSecret {
  id: string;
  client_id: string;
  label: string;
  /** Only in the reply that creates it. */
  secret?: string;
  created_at: string;
  last_used_at: string | null;
  revoked_at: string | null;
}

export interface Webhook {
  id: string;
  url: string;
  secret?: string; // only when created
  status: "active" | "failing" | "failed" | "disabled";
  delivered: number;
  dropped: number;
  next_attempt_at: string;
  last_error: string | null;
  failed_at: string | null;
  failed_reason: string | null;
}

export interface WebhookTest {
  ok: boolean;
  status: number;
  error?: string;
}

/** One kind of evidence behind an isolation level. */
export interface IsolationMark {
  held: boolean;
  status: "current" | "out_of_date" | "failed" | "other_version" | "incomplete" | "none" | "app_protected" | "not_applicable" | "unchecked" | "leak";
  at: string | null;
  reason?: string;
  /** What to do so that a kit run that left something out counts. */
  fix?: string;
  kinds?: number;
  kit_version?: string;
  build?: string;
  manifest_hash?: string;
  /** Who recorded a kit run, as Matura saw it: an operator token by name, or an operator's own sign-in. */
  recorded_by?: string;
  /** Of the tables of the data maps, how many the database protects. */
  database_tables?: number;
  map_tables?: number;
}

/** The isolation level as operators read it, with the evidence behind it (docs/guide/isolation-levels.md). */
export interface IsolationOperator {
  level: IsolationLevelName;
  label: string;
  line: string;
  short: string;
  checked_at: string | null;
  probes: IsolationMark;
  database: IsolationMark;
  separate_storage: IsolationMark;
  not_covered: string[];
  notes: string[];
  manifest_hash: string;
}

/** One run of the data lifecycle: a plan, a check, an isolation check, an app's claim or an operator's word. */
export interface DataRun {
  id: string;
  tenant_id: string | null;
  app: string;
  service: string;
  kind: string;
  state: "queued" | "running" | "succeeded" | "failed";
  result: string | null;
  runner: string;
  map_hash: string | null;
  counted: number;
  kept: number;
  remaining: number;
  final: boolean;
  created_at: string;
  finished_at: string | null;
  report?: unknown;
  operator_detail?: unknown;
}

export interface IsolationService {
  service: string;
  map_hash: string;
  protection: "rls" | "app";
  runtime_role?: string;
  has_login: boolean;
  latest: DataRun | null;
  running: DataRun | null;
  last_passed_at: string | null;
  current: boolean;
  fresh: boolean;
  database_enforced: boolean;
  exceptions: { table: string; reason?: string }[];
}

export interface AppIsolation {
  app: string;
  declared: boolean;
  services: IsolationService[];
  level?: IsolationOperator;
}

/** A registered login into an app's own database: its address is the operator's, its password is never sent back. */
export interface DataLogin {
  id: string;
  service: string;
  purpose: "check" | "delete";
  host: string;
  port: number;
  database: string;
  username: string;
  secret_fingerprint: string;
  sslmode: string;
  status: "untested" | "ok" | "failing";
  tested_at: string | null;
  test_result: { ok?: boolean; connected?: boolean; codes?: string[]; proof_needed?: boolean; proven?: boolean; organisations_sampled?: number; tables?: number } | null;
  proven_at: string | null;
  proven_hash: string | null;
}

export interface DataService {
  service: string;
  hash: string;
  delete_by: "app" | "matura" | "agent";
  tables: number;
  approval: { map_hash: string; approved_at: string } | null;
  approved: boolean;
  logins: DataLogin[];
}

export interface AppDataInfo {
  app: string;
  declared: boolean;
  services: DataService[];
  outside: { what: string; who: string }[];
}

export interface NewDataLogin {
  host: string;
  port: number;
  database: string;
  username: string;
  password: string;
  sslmode: string;
}

export const operatorKeys = {
  all: ["operator"] as const,
  entitlements: (tid: string) => ["operator", "tenant", tid, "entitlements"] as const,
  stats: ["operator", "stats"] as const,
  audit: ["operator", "audit"] as const,
  users: (q: string) => ["operator", "users", q] as const,
  user: (uid: string) => ["operator", "user", uid] as const,
  plans: ["operator", "plans"] as const,
  tokens: ["operator", "tokens"] as const,
  assistant: ["operator", "assistant"] as const,
  ownerInvitation: (tid: string) => ["operator", "tenant", tid, "owner-invitation"] as const,
  tenants: (q: string, status: string) => ["operator", "tenants", q, status] as const,
  appTenants: (app: string) => ["operator", "app", app, "tenants"] as const,
  appSecrets: (app: string) => ["operator", "app", app, "secrets"] as const,
  webhooks: (app: string) => ["operator", "app", app, "webhooks"] as const,
  appData: (app: string) => ["operator", "app", app, "data"] as const,
  appIsolation: (app: string) => ["operator", "app", app, "isolation"] as const,
  appRuns: (app: string) => ["operator", "app", app, "runs"] as const,
  heldRuns: ["operator", "data-runs", "held"] as const,
  serviceInstances: ["operator", "service-instances"] as const,
  signupCounts: (tid: string) => ["operator", "tenant", tid, "signup"] as const,
  // under stats: what changes the counts changes these too
  attention: (status: string) => ["operator", "stats", status] as const,
  tenantLists: ["operator", "tenants"] as const,
  userLists: ["operator", "users"] as const,
  userRecords: ["operator", "user"] as const,
};

// What an action changes, and no more (docs/review/2026-11-29-portal-redesign.md §8.2). Every change is also an event
// in the installation's audit log.
const invalidate = (qc: QueryClient, ...list: QueryKey[]) => Promise.all(list.map((queryKey) => qc.invalidateQueries({ queryKey })));

export const auditChanged = (qc: QueryClient) => invalidate(qc, operatorKeys.audit);

/** A tenant was created, renamed, or changed its status: the lists that name it and the counts. */
export const tenantsChanged = (qc: QueryClient) =>
  Promise.all([
    invalidate(qc, operatorKeys.tenantLists, operatorKeys.stats, operatorKeys.userRecords, operatorKeys.audit),
    qc.invalidateQueries({ queryKey: ["operator", "app"], predicate: (q) => q.queryKey[3] === "tenants" }),
  ]);

export const userChanged = (qc: QueryClient, uid: string) => invalidate(qc, operatorKeys.user(uid), operatorKeys.userLists, operatorKeys.stats, operatorKeys.audit);

/** A plan changed: what every tenant on it may use. */
export const plansChanged = (qc: QueryClient) =>
  Promise.all([
    invalidate(qc, operatorKeys.plans, operatorKeys.audit),
    qc.invalidateQueries({ queryKey: ["operator", "tenant"], predicate: (q) => q.queryKey[3] === "entitlements" }),
  ]);

const tenantPath = (tid: string) => `/v1/tenants/${encodeURIComponent(tid)}`;
const adminPath = (tid: string) => `/admin/v1/tenants/${encodeURIComponent(tid)}`;
const appPath = (slug: string) => `/admin/v1/apps/${encodeURIComponent(slug)}`;
const hookPath = (slug: string, id: string) => `${appPath(slug)}/webhooks/${encodeURIComponent(id)}`;

function operatorEndpoints(api: ApiClient) {
  return {
    stats: () => api.get<Stats>("/admin/v1/stats"),
    /** By slug, 100 at a time; status "" is every status but deleted. */
    tenants: (query: { q: string; status: string; cursor: string }) => {
      const p = new URLSearchParams();
      for (const [k, v] of Object.entries(query)) if (v) p.set(k, v);
      return api.get<TenantList>(`/admin/v1/tenants${p.size ? `?${p}` : ""}`);
    },
    /** By id, USERS_PAGE at a time; after is the last id of the page before. */
    users: (q: string, after: string) => {
      const p = params({ q, after, limit: String(USERS_PAGE) });
      return api.get<{ items: User[] }>(`/admin/v1/users?${p}`).then((r) => r.items);
    },
    user: (uid: string) => api.get<UserDetail>(`/admin/v1/users/${encodeURIComponent(uid)}`),
    setUserStatus: (uid: string, status: "active" | "deactivated") =>
      api.request<User>("PATCH", `/admin/v1/users/${encodeURIComponent(uid)}`, { body: { status } }),
    deleteUser: (uid: string) => api.del(`/admin/v1/users/${encodeURIComponent(uid)}`),
    revokeUserTokens: (uid: string) => api.post<void>(`/admin/v1/users/${encodeURIComponent(uid)}:revoke-tokens`),
    // the installation's own chain only: no tenant's log is read in this area (spec §5.2)
    audit: (q: AuditFilter & { cursor: string }) => api.get<AuditPage>(`/admin/v1/audit?${params({ tenant: "installation", limit: "50", include: "names", ...q })}`),
    verifyAudit: () => api.get<AuditVerification>("/admin/v1/audit:verify?full=true"),
    createTenant: async (body: NewTenant): Promise<Tenant> => {
      const { accept_url, ...made } = await api.post<Tenant & { accept_url?: string }>("/v1/tenants", body);
      if (accept_url) ownerLinks.set(made.id, accept_url);
      return made;
    },
    operatorTokens: () => api.get<{ items: OperatorToken[] }>("/admin/v1/operator-tokens").then((r) => r.items),
    createOperatorToken: (body: { name: string; scopes: string[]; expires_at?: string }) => api.post<OperatorToken>("/admin/v1/operator-tokens", body),
    revokeOperatorToken: (id: string) => api.del(`/admin/v1/operator-tokens/${encodeURIComponent(id)}`),
    ownerInvitation: (tid: string) => api.get<Invitation>(`${adminPath(tid)}/owner-invitation`),
    /** email "" sends it to the same address again. */
    sendOwnerInvitation: (tid: string, email: string) => api.post<Invitation>(`${adminPath(tid)}/owner-invitation`, email ? { email } : undefined),
    plans: () => api.get<{ items: Plan[] }>("/admin/v1/plans").then((r) => r.items),
    createRole: (app: string, body: { name: string; description: string; permissions: string[] }) =>
      api.post<Role>(`/admin/v1/apps/${encodeURIComponent(app)}/roles`, body),
    updateRole: (app: string, name: string, body: { name?: string; description?: string; permissions?: string[] }) =>
      api.patch<Role>(`/admin/v1/apps/${encodeURIComponent(app)}/roles/${encodeURIComponent(name)}`, body),
    deleteRole: (app: string, name: string) => api.del(`/admin/v1/apps/${encodeURIComponent(app)}/roles/${encodeURIComponent(name)}`),
    applyApp: (slug: string, manifest: unknown, dryRun: boolean) => api.put<ApplyResult>(`${appPath(slug)}${dryRun ? "?dry_run=true" : ""}`, manifest),
    /** The tenants that enabled the app, by slug, 50 at a time. */
    appTenants: (app: string, cursor: string) => api.get<TenantList>(`/admin/v1/tenants?${params({ app, cursor })}`),
    appSecrets: (app: string) => api.get<{ items: AppSecret[] }>(`${appPath(app)}/secrets`).then((r) => r.items),
    createAppSecret: (app: string, label: string) => api.post<AppSecret>(`${appPath(app)}/secrets`, { label }),
    revokeAppSecret: (app: string, id: string) => api.del(`${appPath(app)}/secrets/${encodeURIComponent(id)}`),
    webhooks: (app: string) => api.get<{ items: Webhook[] }>(`${appPath(app)}/webhooks`).then((r) => r.items),
    createWebhook: (app: string, url: string) => api.post<Webhook>(`${appPath(app)}/webhooks`, { url }),
    setWebhookStatus: (app: string, id: string, status: "active" | "disabled") => api.request<Webhook>("PATCH", hookPath(app, id), { body: { status } }),
    deleteWebhook: (app: string, id: string) => api.del(hookPath(app, id)),
    /** A new signing secret, shown once; the one it replaces goes on signing for a day. */
    rotateWebhookSecret: (app: string, id: string) => api.post<Webhook>(`${hookPath(app, id)}:rotate-secret`, {}),
    testWebhook: (app: string, id: string) => api.post<WebhookTest>(`${hookPath(app, id)}/test`),
    restartWebhook: (app: string, id: string) =>
      api.post<{ webhook: Webhook; skipped: { retained_events: number; history_pruned: boolean } }>(`${hookPath(app, id)}:restart`, { skip_missed_events: true }),
    /** An operator's word that the app's data of a deleting tenant is gone (audited with the operator). */
    confirmDataDeleted: (tid: string, app: string, service: string, override?: { override_hold: true; reason: string }) =>
      api.post<unknown>(`${adminPath(tid)}/apps/${encodeURIComponent(app)}/bindings/${encodeURIComponent(service)}:data-deleted`, override),
    // the app data map's lifecycle (ADR 0012 section 7.2)
    appData: (app: string) => api.get<AppDataInfo>(`${appPath(app)}/data`),
    appIsolation: (app: string) => api.get<AppIsolation>(`${appPath(app)}/isolation`),
    /** The statements that make a login: text, not JSON. */
    dataGrants: (app: string, service: string, role: string) =>
      api.download(`${appPath(app)}/data/${encodeURIComponent(service)}/grants?${params({ purpose: "check", role })}`).then((b) => b.text()),
    /** The password goes in this one request and is not kept here. */
    putCheckLogin: (app: string, service: string, body: NewDataLogin) => api.put<DataLogin>(`${appPath(app)}/data/${encodeURIComponent(service)}/logins/check`, body),
    removeCheckLogin: (app: string, service: string) => api.del(`${appPath(app)}/data/${encodeURIComponent(service)}/logins/check`),
    testCheckLogin: (app: string, service: string) =>
      api.post<{ login: DataLogin; result: unknown }>(`${appPath(app)}/data/${encodeURIComponent(service)}/logins/check/test`),
    /** A person's own decision: the colon names the action. */
    approveMap: (app: string, service: string, mapHash: string) => api.post<unknown>(`${appPath(app)}/data/${encodeURIComponent(service)}:approve`, { map_hash: mapHash }),
    queueIsolationRun: (app: string, service: string) => api.post<DataRun>(`${appPath(app)}/data/${encodeURIComponent(service)}/isolation-runs`),
    /** Plan or count the rows of one organisation's service, as the provisioner does. */
    queueDataRun: (tid: string, app: string, service: string, kind: "plan" | "check") =>
      api.post<DataRun>(`${adminPath(tid)}/apps/${encodeURIComponent(app)}/bindings/${encodeURIComponent(service)}/data-runs`, { kind }),
    dataRuns: (q: { app?: string; held?: boolean; cursor?: string }) =>
      api.get<{ items: DataRun[]; next_cursor?: string | null }>(`/admin/v1/data-runs?${params({ app: q.app ?? "", held: q.held ? "true" : "", cursor: q.cursor ?? "", limit: "25" })}`),
    dataRun: (id: string) => api.get<DataRun>(`/admin/v1/data-runs/${encodeURIComponent(id)}`),
    putPlan: (id: string, body: PlanBody) => api.put<Plan>(`/admin/v1/plans/${encodeURIComponent(id)}`, body),
    putTenantPlan: (tid: string, body: { plan: string; overrides: Record<string, unknown> }) => api.put<Entitlements>(`${adminPath(tid)}/plan`, body),
    suspend: (tid: string, reason: string) => api.post<Tenant>(`${adminPath(tid)}:suspend`, { reason }),
    resume: (tid: string) => api.post<Tenant>(`${adminPath(tid)}:resume`),
    /** graceDays "" is the installation's own grace period (MATURA_TENANT_DELETE_GRACE). */
    remove: (tid: string, graceDays: string, reason: string, version: number) => {
      const p = new URLSearchParams();
      if (graceDays) p.set("grace_days", graceDays);
      if (reason) p.set("reason", reason);
      return api.request<Tenant>("DELETE", `${adminPath(tid)}${p.size ? `?${p}` : ""}`, { version });
    },
    restore: (tid: string) => api.post<Tenant>(`${adminPath(tid)}:restore`),
    requestSupport: (tid: string, reason: string, duration_minutes: number) =>
      api.post<SupportAccess>(`${adminPath(tid)}/support-access`, { reason, duration_minutes }),
    // tenant routes on which operators act with operator scope (spec §5.3)
    entitlements: (tid: string) => api.get<Entitlements>(`${tenantPath(tid)}/entitlements`),
  };
}

export function useOperatorApi() {
  const { ep } = useApp();
  return useMemo(() => operatorEndpoints(ep.client), [ep]);
}
