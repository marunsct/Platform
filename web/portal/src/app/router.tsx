// SPDX-License-Identifier: Apache-2.0
import { createRootRoute, createRoute, createRouter, lazyRouteComponent, Outlet, type RouterHistory } from "@tanstack/react-router";
import { OperatorLayout } from "./OperatorLayout";
import { Shell } from "./Shell";
import { AccountPage } from "../pages/Account";
import { AgentsPage } from "../pages/Agents";
import { AppsPage } from "../pages/Apps";
import { AuditPage } from "../pages/Audit";
import { HomePage } from "../pages/Home";
import { InvitationsPage } from "../pages/Invitations";
import { MembersPage } from "../pages/Members";
import { NotFoundPage } from "../pages/NotFound";
import { OrganisationsPage } from "../pages/Organisations";
import { OverviewPage } from "../pages/Overview";
import { RolesPage } from "../pages/Roles";
import { ScimPage } from "../pages/Scim";
import { SettingsPage } from "../pages/Settings";
import { SsoPage } from "../pages/Sso";
import { WorkspacesPage } from "../pages/Workspaces";

const root = createRootRoute({ component: () => <Shell />, notFoundComponent: NotFoundPage });
const home = createRoute({ getParentRoute: () => root, path: "/", component: HomePage });
const organisations = createRoute({ getParentRoute: () => root, path: "/organisations", component: OrganisationsPage });
const account = createRoute({ getParentRoute: () => root, path: "/account", component: AccountPage });
const tenant = createRoute({ getParentRoute: () => root, path: "/t/$tid", component: Outlet });
const overview = createRoute({ getParentRoute: () => tenant, path: "/", component: OverviewPage });
const members = createRoute({ getParentRoute: () => tenant, path: "/members", component: MembersPage });
const invitations = createRoute({
  getParentRoute: () => tenant,
  path: "/invitations",
  component: InvitationsPage,
  validateSearch: (s: Record<string, unknown>): { invite?: boolean } => (s.invite === true || s.invite === "true" ? { invite: true } : {}),
});
const apps = createRoute({ getParentRoute: () => tenant, path: "/apps", component: AppsPage });
const workspaces = createRoute({ getParentRoute: () => tenant, path: "/workspaces", component: WorkspacesPage });
const roles = createRoute({ getParentRoute: () => tenant, path: "/roles", component: RolesPage });
const agents = createRoute({ getParentRoute: () => tenant, path: "/agents", component: AgentsPage });
const audit = createRoute({ getParentRoute: () => tenant, path: "/audit", component: AuditPage });
const scim = createRoute({ getParentRoute: () => tenant, path: "/scim", component: ScimPage });
const sso = createRoute({ getParentRoute: () => tenant, path: "/sso", component: SsoPage });
const settings = createRoute({ getParentRoute: () => tenant, path: "/settings", component: SettingsPage });

// the operator area is a chunk of its own, so that other people do not download it
const operatorPages = () => import("../operator/pages");
const operator = createRoute({ getParentRoute: () => root, path: "/operator", component: OperatorLayout });
const dashboard = createRoute({ getParentRoute: () => operator, path: "/", component: lazyRouteComponent(operatorPages, "DashboardPage") });
const operatorTenants = createRoute({ getParentRoute: () => operator, path: "/tenants", component: lazyRouteComponent(operatorPages, "TenantsPage") });
const operatorTenant = createRoute({ getParentRoute: () => operator, path: "/tenants/$tenantId", component: lazyRouteComponent(operatorPages, "TenantDetailPage") });

const operatorPlans = createRoute({ getParentRoute: () => operator, path: "/plans", component: lazyRouteComponent(operatorPages, "PlansPage") });

const operatorServices = createRoute({ getParentRoute: () => operator, path: "/services", component: lazyRouteComponent(operatorPages, "ServicesPage") });

const operatorApps = createRoute({ getParentRoute: () => operator, path: "/apps", component: lazyRouteComponent(operatorPages, "AppsAdminPage") });
const operatorApp = createRoute({ getParentRoute: () => operator, path: "/apps/$slug", component: lazyRouteComponent(operatorPages, "AppAdminPage") });

const operatorUsers = createRoute({ getParentRoute: () => operator, path: "/users", component: lazyRouteComponent(operatorPages, "UsersPage") });
const operatorUser = createRoute({ getParentRoute: () => operator, path: "/users/$userId", component: lazyRouteComponent(operatorPages, "UserDetailPage") });

const operatorAudit = createRoute({ getParentRoute: () => operator, path: "/audit", component: lazyRouteComponent(operatorPages, "InstallationAuditPage") });

const operatorRoutes = operator.addChildren([operatorAudit, dashboard, operatorTenants, operatorTenant, operatorUsers, operatorUser, operatorApps, operatorApp, operatorPlans, operatorServices]);
const routeTree = root.addChildren([home, organisations, account, operatorRoutes, tenant.addChildren([overview, members, invitations, apps, workspaces, roles, agents, audit, scim, sso, settings])]);

export const BASE_PATH = "/portal";

/** history is for tests; the browser's history is the default. */
export function makeRouter(history?: RouterHistory) {
  return createRouter({ routeTree, history, basepath: BASE_PATH, defaultPreload: "intent", scrollRestoration: true });
}

declare module "@tanstack/react-router" {
  interface Register {
    router: ReturnType<typeof makeRouter>;
  }
}
