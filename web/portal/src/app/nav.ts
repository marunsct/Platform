// SPDX-License-Identifier: Apache-2.0
// The portal's places: the two navigations (docs/review/2026-11-29-portal-redesign.md §5.1, §5.2), the name of every
// page, and the way to it (the breadcrumbs). The rail, the top bar, the command palette and the shortcuts read this.
import {
  AppWindow,
  Bot,
  Building2,
  Database,
  FolderKanban,
  KeyRound,
  Layers,
  LayoutDashboard,
  Mail,
  RefreshCw,
  ScrollText,
  Settings,
  ShieldCheck,
  Tags,
  Trash2,
  Users,
} from "lucide-react";
import { t } from "../i18n";

export interface NavItem {
  to: string;
  label: string;
  icon: typeof Users;
  /** Current only at exactly this address. */
  exact?: boolean;
  /** For owners, admins and operators only. */
  admin?: boolean;
  /** The second key of "g then …". */
  key?: string;
}

export interface NavGroup {
  /** Plain words above the links; the first and the last group have none. */
  label?: string;
  items: NavItem[];
}

export const TENANT_NAV: NavGroup[] = [
  { items: [{ to: "/t/$tid", label: "Overview", icon: LayoutDashboard, exact: true, key: "o" }] },
  {
    label: "People",
    items: [
      { to: "/t/$tid/members", label: "Members", icon: Users, key: "m" },
      { to: "/t/$tid/invitations", label: "Invitations", icon: Mail, admin: true, key: "i" },
    ],
  },
  {
    label: "Access",
    items: [
      { to: "/t/$tid/apps", label: "App access", icon: AppWindow, key: "a" },
      { to: "/t/$tid/roles", label: "Roles", icon: ShieldCheck, key: "r" },
      { to: "/t/$tid/collections", label: "Role collections", icon: Layers, admin: true, key: "c" },
      { to: "/t/$tid/workspaces", label: "Workspaces", icon: FolderKanban, key: "w" },
      { to: "/t/$tid/agents", label: "Agents", icon: Bot, admin: true },
    ],
  },
  {
    label: "Security",
    items: [
      { to: "/t/$tid/sso", label: "Single sign-on", icon: KeyRound, admin: true },
      { to: "/t/$tid/scim", label: "Directory sync", icon: RefreshCw, admin: true },
      { to: "/t/$tid/audit", label: "Audit log", icon: ScrollText, admin: true },
    ],
  },
  { items: [{ to: "/t/$tid/settings", label: "Settings", icon: Settings, admin: true, key: "s" }] },
];

export const OPERATOR_NAV: NavGroup[] = [
  { items: [{ to: "/operator", label: "Dashboard", icon: LayoutDashboard, exact: true }] },
  {
    label: "Customers",
    items: [
      { to: "/operator/tenants", label: "Organisations", icon: Building2 },
      { to: "/operator/users", label: "Users", icon: Users },
      { to: "/operator/deletions", label: "Deletions", icon: Trash2 },
    ],
  },
  {
    label: "Platform",
    items: [
      { to: "/operator/apps", label: "Apps", icon: AppWindow },
      { to: "/operator/plans", label: "Plans", icon: Tags },
      { to: "/operator/services", label: "Services", icon: Database },
      { to: "/operator/assistant", label: "Assistant", icon: Bot },
    ],
  },
  {
    items: [
      { to: "/operator/tokens", label: "Operator tokens", icon: KeyRound },
      { to: "/operator/audit", label: "Audit log", icon: ScrollText },
    ],
  },
];

/** The links of an organisation's navigation that a person may open; admin says they may open the admin pages. */
export function tenantNav(admin: boolean): NavGroup[] {
  return TENANT_NAV.map((g) => ({ ...g, items: g.items.filter((i) => admin || !i.admin) })).filter((g) => g.items.length);
}

/** A page's address as the router names it ("/t/$tid/members"), without a trailing slash. */
export const pagePath = (routeId: string) => routeId.replace(/(.)\/$/, "$1");

const PAGES: Record<string, string> = {
  "/organisations": "All organisations",
  "/account": "My account",
  "/join": "Join",
  "/o/$slug": "Your apps",
  "/o/$slug/account": "My account",
  ...Object.fromEntries([...TENANT_NAV, ...OPERATOR_NAV].flatMap((g) => g.items.map((i) => [i.to, i.label]))),
};

export interface Step {
  label: string;
  to?: string;
  params?: Record<string, string>;
}

/**
 * The way to the page at routeId: the organisation or Installation, the page, and the record. Empty for a page that
 * has no place of its own (the home that redirects, an address that does not exist).
 */
export function trail(routeId: string, scope: { tid?: string; organisation?: string; record?: string }): Step[] {
  const path = pagePath(routeId);
  const detail = /^(\/operator\/(?:tenants|users|apps)|\/t\/\$tid\/collections)\/\$\w+$/.exec(path)?.[1];
  const name = PAGES[detail ?? path];
  if (!name) return [];
  const page = t(name);
  if (path.startsWith("/t/$tid")) {
    const params = { tid: scope.tid ?? "" };
    const organisation: Step = { label: scope.organisation ?? t("Organisation"), to: "/t/$tid", params };
    return detail ? [organisation, { label: page, to: detail, params }, { label: scope.record ?? "…" }] : [organisation, { label: page }];
  }
  if (path.startsWith("/operator")) {
    const root: Step = { label: t("Installation"), to: "/operator" };
    return detail ? [root, { label: page, to: detail }, { label: scope.record ?? "…" }] : [root, { label: page }];
  }
  return [{ label: page }];
}
