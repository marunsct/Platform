// SPDX-License-Identifier: Apache-2.0
// The operator area's API calls (/admin/v1 and the tenant routes operators have operator scope on). They live here,
// not in lib/endpoints.ts, so that they load with the area.
import { useMemo } from "react";
import type { QueryClient, QueryKey } from "@tanstack/react-query";
import { useApp } from "../app/context";
import type { ApiClient } from "../lib/api";
import { query as params } from "../lib/endpoints";
import type { App, AuditFilter, AuditPage, AuditVerification, Entitlements, Invitation, Limits, Role, SupportAccess, Tenant, User } from "../lib/types";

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
  changes: { path: string; action: "added" | "changed" | "removed"; before?: unknown; after?: unknown }[];
  roles: { name: string; action: "added" | "changed" | "removed" | "kept"; permissions: string[] }[];
  /** What happened to the app's Keycloak client, or with a dry run would happen. */
  client?: ClientResult;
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

export const operatorKeys = {
  all: ["operator"] as const,
  entitlements: (tid: string) => ["operator", "tenant", tid, "entitlements"] as const,
  stats: ["operator", "stats"] as const,
  audit: ["operator", "audit"] as const,
  users: (q: string) => ["operator", "users", q] as const,
  user: (uid: string) => ["operator", "user", uid] as const,
  plans: ["operator", "plans"] as const,
  assistant: ["operator", "assistant"] as const,
  ownerInvitation: (tid: string) => ["operator", "tenant", tid, "owner-invitation"] as const,
  tenants: (q: string, status: string) => ["operator", "tenants", q, status] as const,
  appTenants: (app: string) => ["operator", "app", app, "tenants"] as const,
  appSecrets: (app: string) => ["operator", "app", app, "secrets"] as const,
  webhooks: (app: string) => ["operator", "app", app, "webhooks"] as const,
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
    /** By slug, 50 at a time; status "" is every status but deleted. */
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
    audit: (q: AuditFilter & { cursor: string }) => api.get<AuditPage>(`/admin/v1/audit?${params({ tenant: "installation", limit: "50", ...q })}`),
    verifyAudit: () => api.get<AuditVerification>("/admin/v1/audit:verify?full=true"),
    createTenant: (body: NewTenant) => api.post<Tenant>("/v1/tenants", body),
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
    testWebhook: (app: string, id: string) => api.post<WebhookTest>(`${hookPath(app, id)}/test`),
    restartWebhook: (app: string, id: string) =>
      api.post<{ webhook: Webhook; skipped: { retained_events: number; history_pruned: boolean } }>(`${hookPath(app, id)}:restart`, { skip_missed_events: true }),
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
