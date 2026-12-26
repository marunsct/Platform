// SPDX-License-Identifier: Apache-2.0
// The router's loaders: what a page reads first, asked for when its link is hovered or focused and again as it opens.
// A loader never makes navigation wait and never reports a failure: the page's own query does. It asks only for what
// the page itself would ask for with the person's role, so that nothing new can be refused.
import type { FetchInfiniteQueryOptions, FetchQueryOptions, QueryClient } from "@tanstack/react-query";
import { launcherKey } from "./Launcher";
import { findOrganisation } from "./organisations";
import { auditQuery, keys, memberFilter, queries } from "./queries";
import type { Endpoints } from "../lib/endpoints";
import { permissions, type Permissions } from "../lib/permissions";

export interface PortalRouterContext {
  queryClient: QueryClient;
  ep: Endpoints;
}

// eslint-disable-next-line @typescript-eslint/no-explicit-any
type Query = FetchQueryOptions<any, any, any, any> | FetchInfiniteQueryOptions<any, any, any, any, any>;

const fetch = (qc: QueryClient, ...list: Query[]) => list.forEach((q) => void ("initialPageParam" in q ? qc.prefetchInfiniteQuery(q as never) : qc.prefetchQuery(q as never)));
export type TenantPage = "overview" | "members" | "invitations" | "apps" | "workspaces" | "roles" | "agents" | "audit" | "scim" | "sso" | "settings";

type Reads = (c: PortalRouterContext, tid: string, search?: object) => Query[];

/**
 * The identity provider's connection as the pages read it (null while there is none), asked of …/sso only when the
 * domains say one is connected: …/sso answers 404 while none is, which the browser reports as an error, and a link
 * that is merely hovered must not.
 */
const connection = ({ ep, queryClient }: PortalRouterContext, t: string): Query => ({
  ...queries.sso(ep, t),
  queryFn: async () => ((await queryClient.fetchQuery(queries.domainsState(ep, t))).sso?.connected ? ep.sso(t) : null),
});

/**
 * What every member reads on a page, and what only some roles do. open: managers, while the organisation is active;
 * plain: those who may not open the admin pages; enter: only as the page opens, not when its link is hovered (lists as
 * long as the organisation is large).
 */
const TENANT_PAGES: Record<TenantPage, { member?: Reads; plain?: Reads; intent?: Reads; enter?: Reads; admin?: Reads; manager?: Reads; owner?: Reads; open?: Reads }> = {
  overview: {
    // the apps tell an empty launcher's two cases apart
    member: ({ ep }, t) => [queries.tenant(ep, t), queries.tenantApps(ep, t)],
    plain: ({ ep }, t) => [queries.memberCount(ep, t)],
    // the launcher is read again whenever it is shown, so only an intent to open the page is worth asking for it
    intent: ({ ep }, t) => [{ queryKey: launcherKey(t), queryFn: () => ep.launcher(t) }],
    admin: ({ ep }, t) => [queries.pendingInvitations(ep, t), queries.workspaces(ep, t), queries.entitlements(ep, t)],
    // what pages/OverviewAdmin.tsx shows (the domains' answer says whether an identity provider is connected)
    open: ({ ep }, t) => [queries.supportAccess(ep, t), queries.pendingInvitations(ep, t, true), queries.auditSinks(ep, t), queries.domainsState(ep, t), queries.recentAudit(ep, t)],
  },
  members: {
    // the apps are what "App access" counts
    member: ({ ep }, t) => [queries.tenantApps(ep, t), queries.apps(ep)],
    enter: ({ ep }, t, search) => [queries.members(ep, t, memberFilter(search))],
    // the organisation's record says whether it moved to access only through roles
    manager: ({ ep }, t) => [queries.signupLinks(ep, t), queries.tenant(ep, t)],
  },
  invitations: { admin: ({ ep }, t) => [queries.invitations(ep, t), queries.apps(ep)], manager: ({ ep }, t) => [queries.signupLinks(ep, t)] },
  apps: {
    member: ({ ep }, t) => [queries.apps(ep), queries.tenantApps(ep, t), queries.workspaces(ep, t)],
    manager: ({ ep }, t) => [queries.bindings(ep, t)],
  },
  workspaces: { member: ({ ep }, t) => [queries.workspaces(ep, t)] },
  roles: { member: ({ ep }, t) => [queries.apps(ep), queries.tenantApps(ep, t)] },
  agents: { admin: ({ ep }, t) => [queries.agents(ep, t), queries.apps(ep)] },
  audit: {},
  scim: { admin: ({ ep }, t) => [queries.groupMappings(ep, t), queries.tenantApps(ep, t), queries.apps(ep)], owner: ({ ep }, t) => [queries.scimTokens(ep, t)] },
  sso: { admin: (c, t) => [queries.domains(c.ep, t), connection(c, t)] },
  settings: {
    admin: (c, t) => [
      queries.tenant(c.ep, t),
      { queryKey: ["tenant", t, "portal"], queryFn: () => c.ep.portalSettings(t) },
      queries.supportAccess(c.ep, t),
      queries.entitlements(c.ep, t),
      queries.apps(c.ep), // the names of the apps it uses
      queries.securityPolicy(c.ep, t),
      connection(c, t),
    ],
  },
};

function pageReads(c: PortalRouterContext, page: TenantPage, tid: string, may: Permissions, search?: object) {
  const p = TENANT_PAGES[page];
  const qc = c.queryClient;
  if (may.canView) {
    fetch(qc, ...(p.admin?.(c, tid) ?? []));
    if (page === "audit") fetch(qc, queries.audit(keys.audit(tid), (q) => c.ep.audit(tid, q), auditQuery(search)));
  } else fetch(qc, ...(p.plain?.(c, tid) ?? []));
  if (may.canManage) fetch(qc, ...(p.manager?.(c, tid) ?? []));
  if (may.isOwner) fetch(qc, ...(p.owner?.(c, tid) ?? []));
}

/** The loader of an organisation's page. search holds the filters of the address that is about to open; opening: it does. */
export function loadTenantPage(c: PortalRouterContext | undefined, page: TenantPage, tid: string, search?: object, opening = false): void {
  if (!c) return;
  const { queryClient: qc, ep } = c;
  // Which organisation this is and its status come first: nothing is asked about one that is pending deletion or not
  // the person's. Both are cached once the portal runs, and asked for beside each other at start-up.
  const run = async () => {
    const [me, mine] = await Promise.all([qc.ensureQueryData(queries.me(ep)), qc.ensureQueryData(queries.tenants(ep))]);
    const entry = mine.find((t) => t.id === tid);
    // an address by slug is replaced by the id first; one pending deletion has no pages; a stranger gets none
    if (!entry && (findOrganisation(mine, tid) || !me.operator)) return;
    if (entry?.status === "pending_deletion") return;
    const { member, intent, enter } = TENANT_PAGES[page];
    fetch(qc, ...(member?.(c, tid) ?? []), ...(intent?.(c, tid) ?? []), ...((opening && enter?.(c, tid, search)) || []));
    const may = permissions(entry?.tenant_role ?? "operator", me.operator);
    pageReads(c, page, tid, may, search);
    if (may.canManage && entry?.status === "active") {
      // the shell's banner above every page (app/SupportBanner.tsx), so that it does not push the page down late
      fetch(qc, queries.supportAccess(ep, tid), ...(TENANT_PAGES[page].open?.(c, tid) ?? []));
    }
  };
  void run().catch(() => {}); // the shell shows why who is signed in could not be read
}

export interface OperatorParams {
  tenantId?: string;
  userId?: string;
  slug?: string;
}

export type OperatorPage = "dashboard" | "tenants" | "tenant" | "users" | "user" | "apps" | "app" | "plans" | "services" | "assistant" | "tokens" | "audit" | "deletions";

/** The loader of an operator's page. The operator area's own module is fetched with it, not with everyone's portal. */
export function loadOperatorPage(c: PortalRouterContext | undefined, page: OperatorPage, params: OperatorParams = {}, search?: object): void {
  if (!c) return;
  const run = async () => {
    // anyone else is told there is no such page, and /admin/v1 would refuse them
    if (!(await c.queryClient.ensureQueryData(queries.me(c.ep))).operator) return;
    (await import("./prefetchOperator")).prefetchOperator(c, page, params, search);
  };
  void run().catch(() => {});
}

// The router's loaders. Their argument is untyped on purpose: the router infers a route's parameters from what its
// loader declares, and a declared type here would become the type of every address's parameters.
// eslint-disable-next-line @typescript-eslint/no-explicit-any
export type Loader = (a: any) => void;

function context(a: { context: unknown }): PortalRouterContext | undefined {
  const c = a.context as Partial<PortalRouterContext>;
  return c.queryClient && c.ep ? (c as PortalRouterContext) : undefined;
}

// The filters of the address that is hovered or being opened. A page that is already open asks for its own as they
// are typed, so its loader must not.
function filters(a: { cause?: string; location?: { search?: object } }): object | undefined {
  return a.cause === "stay" ? undefined : a.location?.search;
}

// loaders return nothing: navigation never waits for them
export const tenantPage = (page: TenantPage): Loader => (a) => loadTenantPage(context(a), page, (a.params as { tid: string }).tid, filters(a), a.cause === "enter");
export const operatorPage = (page: OperatorPage): Loader => (a) => loadOperatorPage(context(a), page, a.params as OperatorParams, filters(a));
