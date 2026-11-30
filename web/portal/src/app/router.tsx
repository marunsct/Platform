// SPDX-License-Identifier: Apache-2.0
// Every address of the portal. Only what most visits start with is in the entry script; each other page is a chunk of
// its own, fetched with its data when its link is hovered or focused (docs/review/2026-11-29-portal-redesign.md §8.2).
import { createRootRouteWithContext, createRoute, createRouter, lazyRouteComponent, Outlet, type RouterHistory } from "@tanstack/react-router";
import { OperatorLayout } from "./OperatorLayout";
import { operatorPage, tenantPage, type PortalRouterContext } from "./prefetch";
import { Shell } from "./Shell";
import { ErrorState, LoadingRows } from "./states";
import { quietSkippedTransitions } from "./viewTransition";
import { HomePage } from "../pages/Home";
import { NotFoundPage } from "../pages/NotFound";
import { OrganisationsPage } from "../pages/Organisations";
import { OverviewPage } from "../pages/Overview";

type Search = Record<string, unknown>;

/** The search parameters a page keeps in its address: each a string, left out when empty. */
function strings<K extends string>(...names: K[]) {
  return (s: Search): { [P in K]?: string } => {
    const out: { [P in K]?: string } = {};
    for (const n of names) {
      const v = s[n];
      // the router reads "?q=42" as a number
      if ((typeof v === "string" && v) || typeof v === "number") out[n] = String(v);
    }
    return out;
  };
}

const root = createRootRouteWithContext<Partial<PortalRouterContext>>()({ component: () => <Shell />, notFoundComponent: NotFoundPage });
const home = createRoute({ getParentRoute: () => root, path: "/", component: HomePage });
const organisations = createRoute({ getParentRoute: () => root, path: "/organisations", component: OrganisationsPage });
const account = createRoute({ getParentRoute: () => root, path: "/account", component: lazyRouteComponent(() => import("../pages/Account"), "AccountPage") });
// a sign-up link, once signed in; before sign-in main.tsx shows the join page without the router (pages/Join.tsx)
const join = createRoute({ getParentRoute: () => root, path: "/join", component: lazyRouteComponent(() => import("../pages/Join"), "JoinPage") });
const tenant = createRoute({ getParentRoute: () => root, path: "/t/$tid", component: Outlet });
const overview = createRoute({ getParentRoute: () => tenant, path: "/", component: OverviewPage, loader: tenantPage("overview") });
const members = createRoute({
  getParentRoute: () => tenant,
  path: "/members",
  component: lazyRouteComponent(() => import("../pages/Members"), "MembersPage"),
  loader: tenantPage("members"),
  validateSearch: strings("q", "role", "status", "source", "member"),
});
const invitations = createRoute({
  getParentRoute: () => tenant,
  path: "/invitations",
  component: lazyRouteComponent(() => import("../pages/Invitations"), "InvitationsPage"),
  loader: tenantPage("invitations"),
  validateSearch: (s: Search): { invite?: boolean; q?: string; state?: string } => ({
    ...(s.invite === true || s.invite === "true" ? { invite: true } : {}),
    ...strings("q", "state")(s),
  }),
});
const apps = createRoute({
  getParentRoute: () => tenant,
  path: "/apps",
  component: lazyRouteComponent(() => import("../pages/Apps"), "AppsPage"),
  loader: tenantPage("apps"),
  validateSearch: strings("open"),
});
const workspaces = createRoute({
  getParentRoute: () => tenant,
  path: "/workspaces",
  component: lazyRouteComponent(() => import("../pages/Workspaces"), "WorkspacesPage"),
  loader: tenantPage("workspaces"),
  validateSearch: strings("q"),
});
const roles = createRoute({
  getParentRoute: () => tenant,
  path: "/roles",
  component: lazyRouteComponent(() => import("../pages/Roles"), "RolesPage"),
  loader: tenantPage("roles"),
  validateSearch: strings("app", "q"),
});
const agents = createRoute({
  getParentRoute: () => tenant,
  path: "/agents",
  component: lazyRouteComponent(() => import("../pages/Agents"), "AgentsPage"),
  loader: tenantPage("agents"),
  validateSearch: strings("q"),
});
const audit = createRoute({
  getParentRoute: () => tenant,
  path: "/audit",
  component: lazyRouteComponent(() => import("../pages/Audit"), "AuditPage"),
  loader: tenantPage("audit"),
  validateSearch: strings("view", "actor", "action", "from", "to", "via"),
});
const scim = createRoute({ getParentRoute: () => tenant, path: "/scim", component: lazyRouteComponent(() => import("../pages/Scim"), "ScimPage"), loader: tenantPage("scim") });
const sso = createRoute({ getParentRoute: () => tenant, path: "/sso", component: lazyRouteComponent(() => import("../pages/Sso"), "SsoPage"), loader: tenantPage("sso") });
const settings = createRoute({
  getParentRoute: () => tenant,
  path: "/settings",
  component: lazyRouteComponent(() => import("../pages/Settings"), "SettingsPage"),
  loader: tenantPage("settings"),
});

// the operator area is a chunk of its own, so that other people do not download it
const operatorPages = () => import("../operator/pages");
const operator = createRoute({ getParentRoute: () => root, path: "/operator", component: OperatorLayout });
const dashboard = createRoute({ getParentRoute: () => operator, path: "/", component: lazyRouteComponent(operatorPages, "DashboardPage"), loader: operatorPage("dashboard") });
const operatorTenants = createRoute({
  getParentRoute: () => operator,
  path: "/tenants",
  component: lazyRouteComponent(operatorPages, "TenantsPage"),
  loader: operatorPage("tenants"),
  validateSearch: strings("q", "status"),
});
const operatorTenant = createRoute({
  getParentRoute: () => operator,
  path: "/tenants/$tenantId",
  component: lazyRouteComponent(operatorPages, "TenantDetailPage"),
  loader: operatorPage("tenant"),
});
const operatorPlans = createRoute({ getParentRoute: () => operator, path: "/plans", component: lazyRouteComponent(operatorPages, "PlansPage"), loader: operatorPage("plans") });
const operatorServices = createRoute({
  getParentRoute: () => operator,
  path: "/services",
  component: lazyRouteComponent(operatorPages, "ServicesPage"),
  loader: operatorPage("services"),
});
const operatorApps = createRoute({ getParentRoute: () => operator, path: "/apps", component: lazyRouteComponent(operatorPages, "AppsAdminPage"), loader: operatorPage("apps") });
const operatorApp = createRoute({ getParentRoute: () => operator, path: "/apps/$slug", component: lazyRouteComponent(operatorPages, "AppAdminPage"), loader: operatorPage("app") });
const operatorUsers = createRoute({
  getParentRoute: () => operator,
  path: "/users",
  component: lazyRouteComponent(operatorPages, "UsersPage"),
  loader: operatorPage("users"),
  validateSearch: strings("q"),
});
const operatorUser = createRoute({ getParentRoute: () => operator, path: "/users/$userId", component: lazyRouteComponent(operatorPages, "UserDetailPage"), loader: operatorPage("user") });
const operatorAssistant = createRoute({
  getParentRoute: () => operator,
  path: "/assistant",
  component: lazyRouteComponent(operatorPages, "AssistantAdminPage"),
  loader: operatorPage("assistant"),
});
const operatorAudit = createRoute({
  getParentRoute: () => operator,
  path: "/audit",
  component: lazyRouteComponent(operatorPages, "InstallationAuditPage"),
  loader: operatorPage("audit"),
  validateSearch: strings("actor", "action", "from", "to", "via"),
});

const operatorRoutes = operator.addChildren([operatorAudit, dashboard, operatorTenants, operatorTenant, operatorUsers, operatorUser, operatorApps, operatorApp, operatorPlans, operatorServices, operatorAssistant]);
const routeTree = root.addChildren([home, organisations, account, join, operatorRoutes, tenant.addChildren([overview, members, invitations, apps, workspaces, roles, agents, audit, scim, sso, settings])]);

export const BASE_PATH = "/portal";

/**
 * history is for tests; the browser's history is the default. Without a context (a query client and the endpoints)
 * nothing is fetched ahead.
 */
export function makeRouter(history?: RouterHistory, context: Partial<PortalRouterContext> = {}) {
  if (typeof document !== "undefined") quietSkippedTransitions(document);
  return createRouter({
    routeTree,
    history,
    context,
    basepath: BASE_PATH,
    defaultPreload: "intent",
    defaultPreloadDelay: 80,
    defaultPreloadStaleTime: 0, // the query client says what is fresh
    scrollRestoration: true,
    // the page cross-fades while the rail stays; a filter changing the address does not fade
    defaultViewTransition: { types: ({ pathChanged }) => (pathChanged ? ["page"] : false) },
    defaultPendingComponent: () => <LoadingRows />,
    // what the pages do not catch: above all a chunk that could not be fetched, which a reload mends
    defaultErrorComponent: ({ error }) => <ErrorState error={error} onRetry={() => location.reload()} />,
  });
}

declare module "@tanstack/react-router" {
  interface Register {
    router: ReturnType<typeof makeRouter>;
  }
}
