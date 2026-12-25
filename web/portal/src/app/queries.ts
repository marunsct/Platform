// SPDX-License-Identifier: Apache-2.0
import { infiniteQueryOptions, QueryClient, queryOptions, useQuery } from "@tanstack/react-query";
import { useParams } from "@tanstack/react-router";
import { useApp } from "./context";
import { signupLinksKey } from "./signupKey";
import { ApiError } from "../lib/api";
import { bindingKeys, bindingsPath, type Binding } from "../lib/bindings";
import type { Endpoints } from "../lib/endpoints";
import { permissions } from "../lib/permissions";
import { retryDelay, shouldRetry } from "../lib/retry";
import type { AuditFilter, AuditPage } from "../lib/types";

export const keys = {
  me: ["me"] as const,
  tenants: ["tenants"] as const,
  apps: ["apps"] as const,
  tenant: (tid: string) => ["tenant", tid] as const,
  members: (tid: string) => ["tenant", tid, "members"] as const,
  memberSessions: (tid: string, uid: string) => ["tenant", tid, "member-sessions", uid] as const,
  invitations: (tid: string) => ["tenant", tid, "invitations"] as const,
  tenantApps: (tid: string) => ["tenant", tid, "apps"] as const,
  grants: (tid: string) => ["tenant", tid, "grants"] as const,
  workspaces: (tid: string) => ["tenant", tid, "workspaces"] as const,
  agents: (tid: string) => ["tenant", tid, "agents"] as const,
  audit: (tid: string) => ["tenant", tid, "audit", "events"] as const,
  auditSinks: (tid: string) => ["tenant", tid, "audit", "sinks"] as const,
  auditRecent: (tid: string) => ["tenant", tid, "audit", "recent"] as const,
  auditVerify: (tid: string) => ["tenant", tid, "audit", "verify"] as const,
  scimTokens: (tid: string) => ["tenant", tid, "scim", "tokens"] as const,
  groupMappings: (tid: string) => ["tenant", tid, "scim", "mappings"] as const,
  domains: (tid: string) => ["tenant", tid, "domains"] as const,
  // under the domains' key, so that what refreshes them refreshes this too
  domainsState: (tid: string) => ["tenant", tid, "domains", "state"] as const,
  sso: (tid: string) => ["tenant", tid, "sso"] as const,
  securityPolicy: (tid: string) => ["tenant", tid, "security-policy"] as const,
  supportAccess: (tid: string) => ["tenant", tid, "support-access"] as const,
  entitlements: (tid: string) => ["tenant", tid, "entitlements"] as const,
  roles: (app: string) => ["roles", app] as const,
  // not under ["tenant", tid]: those are reset when support access starts or ends
  operatorSupport: (tid: string) => ["support", "operator", tid] as const,
};

/** How long what was read counts as fresh: going back within it shows the page at once and asks nothing. */
export const STALE_MS = 30_000;
const SLOW_MS = 300_000; // apps, roles and plans change seldom

export function makeQueryClient(): QueryClient {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: shouldRetry, retryDelay, refetchOnWindowFocus: true, staleTime: STALE_MS, gcTime: 600_000 },
      mutations: { retry: false },
    },
  });
  for (const queryKey of [keys.apps, ["roles"], ["operator", "plans"]]) qc.setQueryDefaults(queryKey, { staleTime: SLOW_MS });
  return qc;
}

const NO_FILTER: AuditFilter = { actor: "", action: "", from: "", to: "" };

/** The server's from and to for two chosen days, in the viewer's own time zone; the last day is included. */
export function dayRange(from: string, to: string): { from: string; to: string } {
  const start = (day: string, add: number) => {
    const d = new Date(`${day}T00:00:00`);
    if (Number.isNaN(d.getTime())) return "";
    d.setDate(d.getDate() + add);
    return d.toISOString();
  };
  return { from: from ? start(from, 0) : "", to: to ? start(to, 1) : "" };
}

/** An address's search parameter as the pages read it: text, "" when it is not there. */
export function searchText(search: object | undefined, name: string): string {
  const v = (search as Record<string, unknown> | undefined)?.[name];
  return typeof v === "string" || typeof v === "number" ? String(v) : "";
}

/** What an audit log asks the server for, given the filters in its address (days as YYYY-MM-DD). */
export function auditQuery(search?: object): AuditFilter {
  const via = searchText(search, "via");
  return { actor: searchText(search, "actor"), action: searchText(search, "action"), ...dayRange(searchText(search, "from"), searchText(search, "to")), ...(via && { via }) };
}

/** How many rows of a long list the portal asks for at once. */
export const ROWS = "50";
const SOON_MS = 2 * 86_400_000;

/** A list the server gives page by page. One that was opened far is not read again whenever the window is looked at. */
export const paged = <P extends { next_cursor?: string | null }>(queryKey: readonly unknown[], load: (cursor: string) => Promise<P>) =>
  infiniteQueryOptions({
    queryKey,
    initialPageParam: "",
    queryFn: ({ pageParam }) => load(pageParam),
    getNextPageParam: (p: P) => p.next_cursor ?? undefined,
    refetchOnWindowFocus: (q) => (q.state.data?.pages.length ?? 0) < 5,
  });

/** What the member list asks the server for, given the filters in its address. */
export const memberFilter = (search?: object) => ({ q: searchText(search, "q").trim(), role: searchText(search, "role"), status: searchText(search, "status"), source: searchText(search, "source") });

/**
 * One factory per read that a page starts with, so that the router's loaders (app/prefetch.ts), start-up and the page
 * ask for the same thing under the same key: useQuery(queries.tenant(ep, tid)). Members, grants and invitations are
 * as many as the organisation is large: useInfiniteQuery, or a count.
 */
export const queries = {
  me: (ep: Endpoints) => queryOptions({ queryKey: keys.me, queryFn: () => ep.me(), staleTime: 60_000 }),
  tenants: (ep: Endpoints) => queryOptions({ queryKey: keys.tenants, queryFn: () => ep.myTenants(), staleTime: 60_000 }),
  apps: (ep: Endpoints) => queryOptions({ queryKey: keys.apps, queryFn: () => ep.apps(), staleTime: SLOW_MS }),
  tenant: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.tenant(tid), queryFn: () => ep.tenant(tid) }),
  members: (ep: Endpoints, tid: string, filter = memberFilter()) =>
    paged([...keys.members(tid), "list", filter], (cursor) => ep.members(tid, { ...filter, limit: ROWS, cursor, count: cursor ? "" : "true" })),
  memberCount: (ep: Endpoints, tid: string) =>
    queryOptions({ queryKey: [...keys.members(tid), "count"], queryFn: () => ep.members(tid, { limit: "1", count: "true" }).then((r) => r.count) }),
  invitations: (ep: Endpoints, tid: string, filter = { q: "", state: "" }) =>
    paged([...keys.invitations(tid), "list", filter], (cursor) => ep.invitations(tid, { ...filter, limit: ROWS, cursor, count: cursor ? "" : "true" })),
  /** How many invitations wait for an answer, or only those that expire within two days. */
  pendingInvitations: (ep: Endpoints, tid: string, soon = false) =>
    queryOptions({
      queryKey: [...keys.invitations(tid), "pending", soon],
      queryFn: () =>
        ep.invitations(tid, { state: "pending", expires_before: soon ? new Date(Date.now() + SOON_MS).toISOString() : "", limit: "1", count: "true" }).then((r) => r.count),
    }),
  tenantApps: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.tenantApps(tid), queryFn: () => ep.tenantApps(tid) }),
  workspaces: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.workspaces(tid), queryFn: () => ep.workspaces(tid) }),
  agents: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.agents(tid), queryFn: () => ep.agents(tid) }),
  signupLinks: (ep: Endpoints, tid: string) => queryOptions({ queryKey: signupLinksKey(tid), queryFn: () => ep.signupLinks(tid) }),
  bindings: (ep: Endpoints, tid: string) =>
    queryOptions({ queryKey: bindingKeys.tenant(tid), queryFn: () => ep.client.get<{ items: Binding[] }>(bindingsPath(tid)).then((r) => r.items) }),
  scimTokens: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.scimTokens(tid), queryFn: () => ep.scimTokens(tid) }),
  groupMappings: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.groupMappings(tid), queryFn: () => ep.groupMappings(tid) }),
  domains: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.domains(tid), queryFn: () => ep.domains(tid) }),
  domainsState: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.domainsState(tid), queryFn: () => ep.domainsState(tid) }),
  /** null while the organisation has no identity provider (as app/sso.ts reads it). */
  sso: (ep: Endpoints, tid: string) =>
    queryOptions({
      queryKey: keys.sso(tid),
      queryFn: async () => {
        try {
          return await ep.sso(tid);
        } catch (e) {
          if (e instanceof ApiError && e.notFound) return null;
          throw e;
        }
      },
    }),
  securityPolicy: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.securityPolicy(tid), queryFn: () => ep.securityPolicy(tid) }),
  supportAccess: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.supportAccess(tid), queryFn: () => ep.supportAccess(tid) }),
  entitlements: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.entitlements(tid), queryFn: () => ep.entitlements(tid) }),
  auditSinks: (ep: Endpoints, tid: string) => queryOptions({ queryKey: keys.auditSinks(tid), queryFn: () => ep.auditSinks(tid) }),
  /** The last few events of an organisation's chain, for its home. */
  recentAudit: (ep: Endpoints, tid: string) =>
    queryOptions({ queryKey: keys.auditRecent(tid), queryFn: () => ep.client.get<AuditPage>(`/v1/tenants/${encodeURIComponent(tid)}/audit?limit=5&include=names`) }),
  /** An audit chain, as app/AuditLog.tsx first reads it. */
  audit: (key: readonly string[], load: (q: AuditFilter & { cursor: string }) => Promise<AuditPage>, filter: AuditFilter = NO_FILTER) =>
    paged([...key, filter.actor, filter.action, filter.from, filter.to, filter.via ?? ""], (cursor) => load({ ...filter, cursor })),
};

export function useMe() {
  const { ep } = useApp();
  return useQuery(queries.me(ep));
}

/** The organisations the signed-in user belongs to, operators included: they reach other tenants from the operator area. */
export function useTenants() {
  const { ep } = useApp();
  return useQuery(queries.tenants(ep));
}

export function useTenantId(): string {
  return useParams({ strict: false, select: (p) => (p as { tid?: string }).tid ?? "" });
}

/** The current tenant and what the signed-in user may do in it. */
export function useCurrentTenant() {
  const tid = useTenantId();
  const tenants = useTenants();
  const me = useMe();
  const entry = tenants.data?.find((t) => t.id === tid);
  const operator = !!me.data?.operator;
  const role = entry?.tenant_role ?? (operator ? "operator" : undefined);
  return {
    tid,
    entry,
    role,
    /** True until the role is known; nothing is allowed or refused before then. */
    loading: tenants.isPending || me.isPending,
    ...permissions(role, operator),
    operator,
    meId: me.data?.user.id,
  };
}
