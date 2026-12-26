// SPDX-License-Identifier: Apache-2.0
// An organisation's portal around its pages: a top bar with the organisation's logo and name, its menu and the
// person's, one centred column and a footer; no rail, no admin navigation, no breadcrumbs.
import { useEffect, useRef } from "react";
import { Link, Outlet, useNavigate, useParams, useRouterState } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { Building2, ChevronsUpDown, ExternalLink, Info, LayoutGrid, LogOut, Monitor, Moon, Server, Settings2, Sun, UserRound } from "lucide-react";
import { portalQueries, supportAddress } from "./branding";
import { useApp } from "./context";
import { findOrganisation } from "./organisations";
import { externalPortal } from "./portalAddress";
import { AccentLine, PortalMark } from "./PortalMark";
import { useThemeChoice } from "./preferences";
import { useMe, useTenants } from "./queries";
import { ErrorState, LoadingRows } from "./states";
import { rememberSession, rememberTenant } from "./theme";
import { PRODUCT, useTitleParts } from "./title";
import type { MyTenant } from "../lib/types";
import { Avatar, Button, cx, DocumentTitleContext, Menu, MenuItem, MenuLabel, MenuSeparator } from "../ui";
import { t } from "../i18n";

const entry = "flex min-h-(--control-h) w-full items-center gap-2 rounded-sm px-2 text-left text-body text-fg-muted outline-none hover:bg-bg-muted hover:text-fg focus:bg-bg-muted focus:text-fg [&_svg]:size-4 [&_svg]:shrink-0";

/** The person's organisations: each opens that organisation's portal, Matura's or its own. */
function OrganisationMenu({ list, current }: { list: MyTenant[]; current?: string }) {
  return (
    <Menu
      label={t("Organisations")}
      align="end"
      trigger={({ open, toggle }) => (
        <Button variant="ghost" onClick={toggle} aria-expanded={open} aria-haspopup="menu" icon={<Building2 aria-hidden className="size-4" />}>
          <span className="max-sm:sr-only">{t("Organisations")}</span>
          <ChevronsUpDown aria-hidden className="size-3.5 max-sm:hidden" />
        </Button>
      )}
    >
      {(close) => (
        <>
          {list.map((org) => {
            const own = externalPortal(org);
            const here = org.id === current;
            const label = (
              <span className="min-w-0 flex-1 truncate">
                {org.name}
                {list.some((o) => o.id !== org.id && o.name === org.name) ? <span className="ml-1.5 font-mono text-small text-fg-muted">{org.slug}</span> : null}
              </span>
            );
            return own ? (
              <a key={org.id} role="menuitem" tabIndex={-1} href={own} rel="noopener noreferrer" onClick={close} aria-current={here ? "true" : undefined} className={cx(entry, here && "font-medium !text-fg")}>
                {label}
                <ExternalLink aria-label={t("its own portal")} className="text-fg-subtle" />
              </a>
            ) : (
              <Link key={org.id} role="menuitem" tabIndex={-1} to="/o/$slug" params={{ slug: org.slug }} onClick={close} aria-current={here ? "true" : undefined} className={cx(entry, here && "font-medium !text-fg")}>
                {label}
              </Link>
            );
          })}
          <MenuSeparator />
          <Link role="menuitem" tabIndex={-1} to="/organisations" onClick={close} className={entry}>
            {t("All organisations")}
          </Link>
        </>
      )}
    </Menu>
  );
}

function PersonMenu({ slug, organisation }: { slug: string; organisation?: MyTenant }) {
  const { auth } = useApp();
  const me = useMe().data;
  const navigate = useNavigate();
  const [theme, pick] = useThemeChoice();
  const id = auth.identity();
  const name = me?.user.display_name || id?.name || me?.user.email || id?.email || t("Signed in");
  const email = me?.user.email || id?.email;
  const role = organisation?.tenant_role;
  return (
    <Menu
      align="end"
      trigger={({ open, toggle }) => (
        // named by its text, not aria-label: a label that leaves out the initials it shows fails label-content-name-mismatch
        <button type="button" onClick={toggle} aria-expanded={open} aria-haspopup="menu" className="flex size-(--control-h) items-center justify-center rounded-full hover:bg-bg-muted">
          <Avatar name={name} id={me?.user.id} />
          <span className="sr-only">{t("Account of {name}", { name })}</span>
        </button>
      )}
    >
      {(close) => {
        const go = (to: string, params?: Record<string, string>) => () => {
          close();
          void navigate({ to, params } as never);
        };
        return (
          <>
            {email && email !== name ? <MenuLabel>{email}</MenuLabel> : null}
            <MenuItem icon={<LayoutGrid />} onSelect={go("/o/$slug", { slug })}>
              {t("Your apps")}
            </MenuItem>
            <MenuItem icon={<UserRound />} onSelect={go("/o/$slug/account", { slug })}>
              {t("My account")}
            </MenuItem>
            <MenuSeparator />
            <MenuLabel>{t("Theme")}</MenuLabel>
            <MenuItem icon={<Sun />} active={theme === "light"} onSelect={() => pick("light")}>
              {t("Light")}
            </MenuItem>
            <MenuItem icon={<Moon />} active={theme === "dark"} onSelect={() => pick("dark")}>
              {t("Dark")}
            </MenuItem>
            <MenuItem icon={<Monitor />} active={theme === "system"} onSelect={() => pick("system")}>
              {t("System")}
            </MenuItem>
            <MenuSeparator />
            {organisation && role === "member" ? (
              <MenuItem icon={<Info />} onSelect={go("/t/$tid", { tid: organisation.id })}>
                {t("Organisation details")}
              </MenuItem>
            ) : null}
            {organisation && (role === "owner" || role === "admin") ? (
              <MenuItem icon={<Settings2 />} onSelect={go("/t/$tid", { tid: organisation.id })}>
                {t("Manage organisation")}
              </MenuItem>
            ) : null}
            {me?.operator ? (
              <MenuItem icon={<Server />} onSelect={go("/operator")}>
                {t("Installation")}
              </MenuItem>
            ) : null}
            <MenuItem icon={<LogOut />} onSelect={() => auth.signOut()}>
              {t("Sign out")}
            </MenuItem>
          </>
        );
      }}
    </Menu>
  );
}

export default function UserFrame() {
  const { ep, auth, config } = useApp();
  const slug = useParams({ strict: false, select: (p) => (p as { slug?: string }).slug ?? "" });
  const me = useMe();
  const tenants = useTenants();
  const organisation = findOrganisation(tenants.data, slug);
  const info = useQuery(portalQueries.info(ep, slug)).data;
  const product = config.product || PRODUCT;
  // nothing is said of an organisation that is not the person's
  const name = info?.organisation.name ?? organisation?.name;
  const titleParts = useTitleParts(config.product, name);
  const support = supportAddress(info?.organisation.support_url);
  const main = useRef<HTMLElement>(null);
  // without knowing who is signed in and their organisations, no page can be shown
  const failed = me.isLoadingError ? me : tenants.isLoadingError ? tenants : null;
  const path = useRouterState({ select: (s) => s.location.pathname });
  const sid = auth.identity()?.sid;
  const member = organisation?.id;
  useEffect(() => {
    if (!member) return;
    rememberTenant(member);
    rememberSession(sid); // an organisation is open: nothing left to ask in this sign-in
  }, [member, sid, path]);

  return (
    <DocumentTitleContext.Provider value={titleParts}>
      <div className="flex min-h-dvh flex-col">
        <a
          href="#content"
          // the router owns the address: the focus moves, the address stays
          onClick={(e) => {
            e.preventDefault();
            main.current?.focus();
          }}
          className="sr-only rounded-sm bg-accent px-3 py-2 text-body font-medium text-accent-fg focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-50"
        >
          {t("Skip to content")}
        </a>
        <header className="sticky top-0 z-20 shrink-0 bg-bg-elevated">
          <div className="mx-auto flex h-14 w-full max-w-content items-center gap-2 px-(--gutter)">
            <div className="flex min-w-0 flex-1">
              <Link to="/o/$slug" params={{ slug }} className="flex min-w-0 items-center gap-2.5 rounded-sm">
                <PortalMark name={name ?? product} id={organisation?.id ?? info?.organisation.id} logo={info?.organisation.logo} />
              </Link>
            </div>
            {tenants.data ? <OrganisationMenu list={tenants.data} current={organisation?.id} /> : null}
            <PersonMenu slug={slug} organisation={organisation} />
          </div>
          <AccentLine accent={info?.organisation.accent} />
        </header>
        <main ref={main} id="content" tabIndex={-1} className="mx-auto w-full max-w-content flex-1 px-(--gutter) py-8 outline-none">
          {failed ? (
            <ErrorState error={failed.error} onRetry={() => void failed.refetch()} extra={<Button onClick={() => auth.signOut()}>{t("Sign out")}</Button>} />
          ) : me.isPending || tenants.isPending ? (
            <LoadingRows />
          ) : (
            <Outlet />
          )}
        </main>
        <footer className="shrink-0 border-org border-border">
          <div className="mx-auto flex w-full max-w-content flex-wrap items-center justify-between gap-2 px-(--gutter) py-4 text-small text-fg-muted">
            {support ? (
              <a href={support} rel="noopener noreferrer" className="rounded-sm text-accent-text hover:underline">
                {t("Support")}
              </a>
            ) : (
              <span />
            )}
            <span>{t("Powered by {product}", { product })}</span>
          </div>
        </footer>
      </div>
    </DocumentTitleContext.Provider>
  );
}
