// SPDX-License-Identifier: Apache-2.0
// The operator area's API calls (/admin/v1 and the tenant routes operators have operator scope on). They live here,
// not in lib/endpoints.ts, so that they load with the area.
import { useMemo } from "react";
import { useApp } from "../app/context";
import type { ApiClient } from "../lib/api";
import { query as params } from "../lib/endpoints";
import type { AuditFilter, AuditPage, AuditVerification, Entitlements, Invitation, Limits, Placement, Role, SupportAccess, Tenant, User } from "../lib/types";

export type { Entitlements };

export interface Stats {
  tenants: Record<string, number>; // by status, plus "total"
  users: Record<string, number>;
  apps: { total: number; items: { app: string; status: string; tenants: number }[] };
}

export interface TenantSummary extends Tenant {
  member_count: number;
}

export interface TenantList {
  items: TenantSummary[];
  next_cursor?: string; // present while more remain
}

export interface TenantPlacement extends Placement {
  id: string;
  app_id: string;
  database_name: string | null;
  schema_name: string | null;
  error?: string;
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

export const operatorKeys = {
  all: ["operator"] as const,
  entitlements: (tid: string) => ["operator", "tenant", tid, "entitlements"] as const,
  placements: (tid: string) => ["operator", "tenant", tid, "placements"] as const,
  stats: ["operator", "stats"] as const,
  audit: ["operator", "audit"] as const,
  users: (q: string) => ["operator", "users", q] as const,
  user: (uid: string) => ["operator", "user", uid] as const,
  plans: ["operator", "plans"] as const,
  ownerInvitation: (tid: string) => ["operator", "tenant", tid, "owner-invitation"] as const,
  tenants: (q: string, status: string) => ["operator", "tenants", q, status] as const,
};

const tenantPath = (tid: string) => `/v1/tenants/${encodeURIComponent(tid)}`;
const adminPath = (tid: string) => `/admin/v1/tenants/${encodeURIComponent(tid)}`;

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
    verifyAudit: () => api.get<AuditVerification>("/admin/v1/audit:verify"),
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
    placements: (tid: string) => api.get<{ items: TenantPlacement[] }>(`${tenantPath(tid)}/placements`).then((r) => r.items),
  };
}

export function useOperatorApi() {
  const { ep } = useApp();
  return useMemo(() => operatorEndpoints(ep.client), [ep]);
}
