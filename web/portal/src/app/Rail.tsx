// SPDX-License-Identifier: Apache-2.0
// The ink rail: which organisation (or the whole installation), its pages in groups, and the person. It is the main
// navigation on a desktop and fills the drawer on a phone (docs/review/2026-11-29-portal-redesign.md §4.2, §5).
import { lazy, Suspense, useState, type ReactNode } from "react";
import { Link, useMatches } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { Check, Keyboard, LogOut, Monitor, Moon, PanelLeftClose, PanelLeftOpen, Sun, UserRound, X } from "lucide-react";
import { canCreateTenant } from "./access";
import { useApp } from "./context";
import { OPERATOR_NAV, tenantNav, type NavItem } from "./nav";
import { OrganisationSwitcher } from "./OrganisationSwitcher";
import { findOrganisation } from "./organisations";
import { useThemeChoice } from "./preferences";
import { keys, useCurrentTenant, useMe, useTenants } from "./queries";
import { setSingleKeys, useSingleKeys } from "./shortcuts";
import { lastTenant } from "./theme";
import { PRODUCT } from "./title";
import { t } from "../i18n";
import { permissions } from "../lib/permissions";
import { Avatar, Badge, cx, Menu, MenuItem, MenuLabel, MenuSeparator, Tooltip } from "../ui";

// opened on demand: a chunk of its own
const CreateTenant = lazy(() => import("./CreateTenant").then((m) => ({ default: m.CreateTenant })));

/** Whether the account holds the operator role, usable now or after a second factor. */
function useOperatorAccount() {
  const me = useMe().data;
  return !!me?.operator || !!me?.operator_second_factor_required;
}

/** Whether the page shown is in the operator area, for an operator (others get Not found there). */
export function useInOperatorArea(): boolean {
  const matches = useMatches();
  const operator = useOperatorAccount();
  return operator && !!matches.at(-1)?.routeId.startsWith("/operator");
}

/** The tenant the rail is about: the one in the address, else the last one visited (on pages like My account). */
export function useNavTenant() {
  const tenants = useTenants();
  const { tid } = useCurrentTenant();
  const operator = !!useMe().data?.operator;
  const id = tid || lastTenant() || "";
  const entry = findOrganisation(tenants.data, id) ?? (tid ? undefined : tenants.data?.[0]);
  // someone else's organisation has no pages to offer a person who is not an operator
  const foreign = !entry && !operator && tenants.isSuccess;
  return { tid: entry?.id ?? (foreign ? "" : tid), entry };
}

/** The name of the rail's organisation; an operator may be looking at one that is not in their list. */
export function useOrganisationName(): string | undefined {
  const tenants = useTenants();
  const { tid, entry } = useNavTenant();
  const { ep } = useApp();
  const operator = !!useMe().data?.operator;
  const other = useQuery({ queryKey: keys.tenant(tid), queryFn: () => ep.tenant(tid), enabled: operator && !!tid && !entry && tenants.isSuccess });
  return entry?.name ?? other.data?.name;
}

function TenantSwitcher({ collapsed }: { collapsed: boolean }) {
  const tenants = useTenants();
  const { tid, entry } = useNavTenant();
  const me = useMe().data;
  const [creating, setCreating] = useState(false);
  const installation = useInOperatorArea();
  const operatorAccount = useOperatorAccount();
  const known = useOrganisationName();
  const name = installation ? t("Installation") : (known ?? t(tid ? "Organisation" : "Choose organisation"));
  const role = installation || !tid ? undefined : (entry?.tenant_role ?? (me?.operator ? "operator" : undefined));

  if (tenants.isPending) return <div className="h-11 w-full animate-pulse rounded-sm bg-rail-hover motion-reduce:animate-none" />;
  return (
    <>
      {creating ? (
        <Suspense fallback={null}>
          <CreateTenant open onClose={() => setCreating(false)} />
        </Suspense>
      ) : null}
      <OrganisationSwitcher
        list={tenants.data ?? []}
        tid={tid}
        name={name}
        role={role}
        collapsed={collapsed}
        installation={installation}
        operator={operatorAccount}
        onCreate={canCreateTenant(me) ? () => setCreating(true) : undefined}
      />
    </>
  );
}

const link = "flex h-(--control-h) w-full items-center gap-2.5 rounded-sm px-2 text-body text-rail-fg-muted transition-colors hover:bg-rail-hover hover:text-rail-fg";

function NavLink({ item, tid, collapsed, onNavigate }: { item: Omit<NavItem, "admin" | "key">; tid?: string; collapsed: boolean; onNavigate?: () => void }) {
  const Icon = item.icon;
  const label = t(item.label);
  const a = (
    <Link
      to={item.to}
      params={(tid ? { tid } : undefined) as never}
      onClick={onNavigate}
      activeOptions={{ exact: !!item.exact, includeSearch: false }}
      className={cx(link, collapsed && "justify-center px-0")}
      activeProps={{ className: "bg-rail-active !text-rail-fg font-medium", "aria-current": "page" }}
    >
      <Icon className="size-4 shrink-0" aria-hidden />
      <span className={collapsed ? "sr-only" : "truncate"}>{label}</span>
    </Link>
  );
  return collapsed ? (
    <Tooltip label={label} describes={false} placement="right" className="w-full">
      {a}
    </Tooltip>
  ) : (
    a
  );
}

function UserMenu({ collapsed, onShortcuts }: { collapsed: boolean; onShortcuts: () => void }) {
  const { auth } = useApp();
  const me = useMe();
  const [theme, pick] = useThemeChoice();
  const single = useSingleKeys();
  const id = auth.identity();
  const name = me.data?.user.display_name || id?.name || me.data?.user.email || id?.email || t("Signed in");
  const email = me.data?.user.email || id?.email;
  return (
    <Menu
      side="top"
      className="w-full"
      trigger={({ open, toggle }) => (
        <button
          type="button"
          onClick={toggle}
          aria-expanded={open}
          aria-haspopup="menu"
          className={cx("flex w-full items-center gap-2 rounded-sm p-1.5 text-left hover:bg-rail-hover", collapsed && "justify-center px-0")}
        >
          <Avatar name={name} id={me.data?.user.id} />
          <span className={collapsed ? "sr-only" : "min-w-0 flex-1"}>
            <span className="block truncate text-small font-medium text-rail-fg">{name}</span>
            {email && email !== name ? <span className="block truncate text-caption font-normal text-rail-fg-muted">{email}</span> : null}
          </span>
          {me.data?.operator && !collapsed ? <Badge tone="accent">{t("operator")}</Badge> : null}
        </button>
      )}
    >
      {(close) => (
        <>
          <MenuLabel>{t("Theme")}</MenuLabel>
          <MenuItem icon={<Sun />} active={theme === "light"} onSelect={() => pick("light")}>{t("Light")}</MenuItem>
          <MenuItem icon={<Moon />} active={theme === "dark"} onSelect={() => pick("dark")}>{t("Dark")}</MenuItem>
          <MenuItem icon={<Monitor />} active={theme === "system"} onSelect={() => pick("system")}>{t("System")}</MenuItem>
          <MenuSeparator />
          <MenuItem
            icon={<Keyboard />}
            onSelect={() => {
              close();
              onShortcuts();
            }}
          >
            {t("Keyboard shortcuts")}
          </MenuItem>
          <MenuItem onSelect={() => setSingleKeys(!single)} icon={single ? <Check /> : <span className="block size-4" />}>
            {single ? t("Single-key shortcuts: on") : t("Single-key shortcuts: off")}
          </MenuItem>
          <MenuSeparator />
          <MenuItem icon={<LogOut />} onSelect={() => auth.signOut()}>{t("Sign out")}</MenuItem>
        </>
      )}
    </Menu>
  );
}

export interface RailProps {
  /** Folded to icons (a desktop). */
  collapsed?: boolean;
  /** Offers folding and unfolding. */
  onCollapse?: (collapsed: boolean) => void;
  /** In the drawer: closes it, as following a link in it does. */
  onNavigate?: () => void;
  onShortcuts: () => void;
}

const iconButton = "inline-flex size-8 shrink-0 items-center justify-center rounded-sm text-rail-fg-muted hover:bg-rail-hover hover:text-rail-fg";

export function Rail({ collapsed = false, onCollapse, onNavigate, onShortcuts }: RailProps) {
  const { config } = useApp();
  const { tid, entry } = useNavTenant();
  const installation = useInOperatorArea();
  const operator = !!useMe().data?.operator;
  const { canView } = permissions(entry?.tenant_role ?? (operator ? "operator" : undefined));
  const groups = installation ? OPERATOR_NAV : tid ? tenantNav(canView) : [];
  const product = config.product || PRODUCT;
  return (
    <nav
      aria-label={t("Main")}
      data-rail
      className={cx("flex h-full min-h-0 flex-col gap-3 bg-rail-bg py-3 text-rail-fg", collapsed ? "px-2" : "px-3", installation && "rail-installation")}
    >
      <div className={cx("flex shrink-0 items-center gap-2", collapsed ? "flex-col" : "px-1")}>
        <span aria-hidden className="inline-flex size-6 shrink-0 items-center justify-center rounded-sm bg-rail-fg text-caption font-bold text-rail-bg">
          {product.slice(0, 1).toUpperCase()}
        </span>
        <span className={collapsed ? "sr-only" : "min-w-0 flex-1 truncate text-body font-semibold"}>{product}</span>
        {onCollapse ? (
          <button type="button" className={iconButton} aria-label={collapsed ? t("Expand sidebar") : t("Collapse sidebar")} onClick={() => onCollapse(!collapsed)}>
            {collapsed ? <PanelLeftOpen aria-hidden className="size-4" /> : <PanelLeftClose aria-hidden className="size-4" />}
          </button>
        ) : onNavigate ? (
          <button type="button" className={iconButton} aria-label={t("Close menu")} onClick={onNavigate}>
            <X aria-hidden className="size-4" />
          </button>
        ) : null}
      </div>
      <div className="shrink-0">
        <TenantSwitcher collapsed={collapsed} />
        {installation ? (
          <p className={collapsed ? "sr-only" : "mt-2 px-1 text-caption font-normal text-rail-fg-muted"}>{t("Installation: operator pages, across every organisation")}</p>
        ) : null}
      </div>
      <div className="-mx-1 flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-1 py-0.5">
        {groups.map((g, i) => (
          <Group key={g.label ?? i} label={g.label && t(g.label)} collapsed={collapsed}>
            {g.items.map((n) => (
              <NavLink key={n.to} item={n} tid={installation ? undefined : tid} collapsed={collapsed} onNavigate={onNavigate} />
            ))}
          </Group>
        ))}
      </div>
      <div className="flex shrink-0 flex-col gap-1 border-t border-rail-border pt-2">
        <NavLink item={{ to: "/account", label: t("My account"), icon: UserRound }} collapsed={collapsed} onNavigate={onNavigate} />
        <UserMenu collapsed={collapsed} onShortcuts={onShortcuts} />
      </div>
    </nav>
  );
}

function Group({ label, collapsed, children }: { label?: string; collapsed: boolean; children: ReactNode }) {
  return (
    <div className={cx("flex flex-col gap-0.5", collapsed && label && "border-t border-rail-border pt-3")}>
      {label ? <div className={collapsed ? "sr-only" : "px-2 pb-0.5 text-caption text-rail-fg-muted"}>{label}</div> : null}
      {children}
    </div>
  );
}
