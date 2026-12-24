// SPDX-License-Identifier: Apache-2.0
// Every address of the portal. Only what most visits start with is in the entry script; each other page is a chunk of
// its own, fetched with its data when its link is hovered or focused (docs/review/2026-11-29-portal-redesign.md §8.2).
import { createRootRouteWithContext, createRoute, createRouter, lazyRouteComponent, Outlet, type RouterHistory } from "@tanstack/react-router";
import { OperatorLayout } from "./OperatorLayout";
import { operatorPage, tenantPage, type PortalRouterContext } from "./prefetch";
import { Frame } from "./Shell";
import { ErrorState, LoadingRows } from "./states";
import { quietSkippedTransitions } from "./viewTransition";
import { HomePage } from "../pages/Home";
import { NotFoundPage } from "../pages/NotFound";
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

/** Search parameters that are on or left out. */
function flags<K extends string>(...names: K[]) {
  return (s: Search): { [P in K]?: boolean } => {
    const out: { [P in K]?: boolean } = {};
    for (const n of names) if (s[n] === true || s[n] === "true") out[n] = true;
    return out;
  };
}

// the admin frame, or a member's frame for an organisation's portal (/o/…): Shell.tsx chooses
const root = createRootRouteWithContext<Partial<PortalRouterContext>>()({ component: () => <Frame />, notFoundComponent: NotFoundPage });
const home = createRoute({ getParentRoute: () => root, path: "/", component: HomePage });
const organisations = createRoute({ getParentRoute: () => root, path: "/organisations", component: lazyRouteComponent(() => import("../pages/Organisations"), "OrganisationsPage") });
const account = createRoute({ getParentRoute: () => root, path: "/account", component: lazyRouteComponent(() => import("../pages/Account"), "AccountPage") });
// a sign-up link, once signed in; before sign-in main.tsx shows the join page without the router (pages/Join.tsx)
const join = createRoute({ getParentRoute: () => root, path: "/join", component: lazyRouteComponent(() => import("../pages/Join"), "JoinPage") });
// an organisation's portal for its members, in UserShell (docs/review/2026-11-30-portals-roles-linking.md §1.2)
const orgPortal = createRoute({ getParentRoute: () => root, path: "/o/$slug", component: Outlet });
const orgHome = createRoute({ getParentRoute: () => orgPortal, path: "/", component: lazyRouteComponent(() => import("../pages/OrgPortal"), "OrgPortalPage") });
const orgAccount = createRoute({ getParentRoute: () => orgPortal, path: "/account", component: lazyRouteComponent(() => import("../pages/Account"), "AccountPage") });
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
  // invite and signup open a dialog, which takes the other values of the link (lib/prefill.ts)
  validateSearch: (s: Search) => ({
    ...flags("invite", "signup")(s),
    ...strings("q", "state", "email", "tenant_role", "label", "max_uses", "domains", "expiry")(s),
  }),
});
const apps = createRoute({
  getParentRoute: () => tenant,
  path: "/apps",
  component: lazyRouteComponent(() => import("../pages/Apps"), "AppsPage"),
  loader: tenantPage("apps"),
  validateSearch: strings("open", "review"),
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
// role collections (docs/review/2026-11-30-portals-roles-linking.md §2.6)
const collections = createRoute({
  getParentRoute: () => tenant,
  path: "/collections",
  component: lazyRouteComponent(() => import("../pages/Collections"), "CollectionsPage"),
  validateSearch: strings("q"),
});
const collection = createRoute({
  getParentRoute: () => tenant,
  path: "/collections/$id",
  component: lazyRouteComponent(() => import("../pages/Collection"), "CollectionPage"),
  validateSearch: strings("tab"),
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
const sso = createRoute({
  getParentRoute: () => tenant,
  path: "/sso",
  component: lazyRouteComponent(() => import("../pages/Sso"), "SsoPage"),
  loader: tenantPage("sso"),
  validateSearch: (s: Search) => ({ ...flags("connect")(s), ...strings("protocol", "display_name", "discovery_url", "client_id", "metadata_url", "default_tenant_role")(s) }),
});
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
const operatorDeletions = createRoute({
  getParentRoute: () => operator,
  path: "/deletions",
  component: lazyRouteComponent(operatorPages, "DeletionsPage"),
  loader: operatorPage("deletions"),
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
const operatorTokens = createRoute({
  getParentRoute: () => operator,
  path: "/tokens",
  component: lazyRouteComponent(() => import("../operator/OperatorTokens"), "OperatorTokensPage"),
  loader: operatorPage("tokens"),
});
const operatorAudit = createRoute({
  getParentRoute: () => operator,
  path: "/audit",
  component: lazyRouteComponent(operatorPages, "InstallationAuditPage"),
  loader: operatorPage("audit"),
  validateSearch: strings("actor", "action", "from", "to", "via"),
});

const operatorRoutes = operator.addChildren([operatorAudit, dashboard, operatorTenants, operatorTenant, operatorDeletions, operatorUsers, operatorUser, operatorApps, operatorApp, operatorPlans, operatorServices, operatorAssistant, operatorTokens]);
const routeTree = root.addChildren([
  home,
  organisations,
  account,
  join,
  operatorRoutes,
  orgPortal.addChildren([orgHome, orgAccount]),
  tenant.addChildren([overview, members, invitations, apps, workspaces, roles, collections, collection, agents, audit, scim, sso, settings]),
]);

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
