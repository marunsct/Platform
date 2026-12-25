// SPDX-License-Identifier: Apache-2.0
// The frame of every page: the rail (a drawer on a phone), the top bar, and what stands above or instead of the page
// (a support request, an organisation pending deletion or not one's own).
import { lazy, Suspense, useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { Navigate, Outlet, useMatches, useNavigate, useRouterState } from "@tanstack/react-router";
import { useApp } from "./context";
import { findOrganisation } from "./organisations";
import { useRailCollapsed } from "./preferences";
import { tenantNav } from "./nav";
import { useCurrentTenant, useMe, useTenants } from "./queries";
import { Rail, useInOperatorArea, useOrganisationName } from "./Rail";
import { useShortcuts } from "./shortcuts";
import { ErrorState, LoadingRows } from "./states";
import { rememberSession, rememberTenant } from "./theme";
import { useTitleParts } from "./title";
import { TopBar } from "./TopBar";
import { UserShell } from "./UserShell";
import { Button, cx, DocumentTitleContext, Drawer } from "../ui";
import { t } from "../i18n";

// states few people meet, and what opens on demand: chunks of their own
const PendingDeletion = lazy(() => import("./PendingDeletion").then((m) => ({ default: m.PendingDeletion })));
const supportNote = () => import("./SupportNote");
const SupportNote = lazy(() => supportNote().then((m) => ({ default: m.SupportNote })));
const WhileSupported = lazy(() => supportNote().then((m) => ({ default: m.WhileSupported })));
const SupportBanner = lazy(() => import("./SupportBanner").then((m) => ({ default: m.SupportBanner })));
const NotMember = lazy(() => import("./NotMember").then((m) => ({ default: m.NotMember })));
const SecondFactorNeeded = lazy(() => import("./SecondFactor").then((m) => ({ default: m.SecondFactorNeeded })));
const loadPalette = () => import("./CommandPalette");
const AssistantGate = lazy(() => import("./AssistantGate"));
const Palette = lazy(() => loadPalette().then((m) => ({ default: m.PortalPalette })));
const ShortcutList = lazy(() => loadPalette().then((m) => ({ default: m.ShortcutList })));

/** Whether a thing opened on demand has been asked for: it stays mounted from then on, so that it can leave. */
function useOnce(open: boolean) {
  const asked = useRef(false);
  asked.current ||= open;
  return asked.current;
}

/**
 * The frame of the page at the address: an organisation's portal for its members (/o/<name>) has UserShell, without
 * the admin navigation (docs/review/2026-11-30-portals-roles-linking.md §1.2); every other page has Shell.
 */
export function Frame() {
  const portal = useMatches().some((m) => m.routeId.startsWith("/o/"));
  return portal ? <UserShell /> : <Shell />;
}

export function Shell({ children }: { children?: ReactNode }) {
  const [menu, setMenu] = useState(false);
  const [search, setSearch] = useState(false);
  const [shortcuts, setShortcuts] = useState(false);
  const [collapsed, fold] = useRailCollapsed();
  const { auth, config } = useApp();
  const { tid, role, loading, entry, canView } = useCurrentTenant();
  const me = useMe();
  const tenants = useTenants();
  const navigate = useNavigate();
  const installation = useInOperatorArea();
  const organisation = useOrganisationName();
  const titleParts = useTitleParts(config.product, installation ? t("Installation") : tid ? organisation : undefined);
  const main = useRef<HTMLElement>(null);
  // without knowing who is signed in and their organisations, no page can be shown
  const failed = me.isLoadingError ? me : tenants.isLoadingError ? tenants : null;
  // /t/<slug>/… is accepted and replaced by the id form
  const routeId = useMatches().at(-1)?.routeId ?? "/t/$tid/";
  const named = tid && !entry ? findOrganisation(tenants.data, tid) : undefined;
  // operators reach other organisations with support access; for everyone else such an address leads nowhere
  const foreign = !!tid && !entry && !named && tenants.isSuccess && me.data?.operator === false;
  const sid = auth.identity()?.sid;
  const member = entry?.id;
  useEffect(() => {
    if (!member) return;
    rememberTenant(member);
    rememberSession(sid); // an organisation is open: nothing left to ask in this sign-in
  }, [member, sid]);
  // going to another page closes what was opened to get there
  const path = useRouterState({ select: (s) => s.location.pathname });
  useEffect(() => {
    setMenu(false);
    setSearch(false);
  }, [path]);

  const go = (to: string) => () => void navigate({ to, params: { tid } as never });
  const pages = tid && !installation && !loading && !foreign && entry?.status !== "pending_deletion" ? tenantNav(canView).flatMap((g) => g.items) : [];
  useShortcuts({
    "mod+k": () => setSearch(true),
    "/": () => setSearch(true),
    "?": () => setShortcuts(true),
    ...Object.fromEntries(pages.filter((p) => p.key).map((p) => [`g ${p.key}`, go(p.to)])),
  });
  const openShortcuts = useCallback(() => {
    setMenu(false);
    setShortcuts(true);
  }, []);
  const searching = useOnce(search);
  const listing = useOnce(shortcuts);

  return (
    <DocumentTitleContext.Provider value={titleParts}>
      <div className="flex min-h-dvh">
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
        <aside className={cx("sticky top-0 z-30 hidden h-dvh shrink-0 md:block", collapsed ? "w-(--rail-width-collapsed)" : "w-(--rail-width)")}>
          <Rail collapsed={collapsed} onCollapse={fold} onShortcuts={openShortcuts} />
        </aside>
        <Drawer open={menu} onClose={() => setMenu(false)} label={t("Menu")}>
          <Rail onNavigate={() => setMenu(false)} onShortcuts={openShortcuts} />
        </Drawer>
        <div className="flex min-w-0 flex-1 flex-col">
          <TopBar onMenu={() => setMenu(true)} onSearch={() => setSearch(true)} onSearchIntent={() => void loadPalette()} />
          <main ref={main} id="content" tabIndex={-1} className="mx-auto w-full max-w-content flex-1 px-(--gutter) py-8 outline-none">
            {failed ? (
              <ErrorState error={failed.error} onRetry={() => void failed.refetch()} extra={<Button onClick={() => auth.signOut()}>{t("Sign out")}</Button>} />
            ) : named ? (
              <Navigate to={routeId as "/t/$tid"} params={{ tid: named.id }} search={true as never} hash={true} replace />
            ) : me.isPending ? (
              <LoadingRows />
            ) : (
              <Suspense fallback={<LoadingRows />}>
                {foreign && me.data?.operator_second_factor_required ? (
                  <SecondFactorNeeded />
                ) : foreign ? (
                  <NotMember key={tid} />
                ) : (
                  <>
                    {tid && !loading && role === "operator" ? <SupportNote tid={tid} /> : null}
                    {/* loaded for those it concerns; the page does not wait for it */}
                    <Suspense fallback={null}>
                      {tid && (role === "owner" || role === "admin") && entry?.status === "active" ? <SupportBanner key={tid} tid={tid} owner={role === "owner"} /> : null}
                    </Suspense>
                    {/* an organisation's pages wait for its status: one pending deletion has none to show */}
                    {tid && loading ? (
                      <LoadingRows />
                    ) : tid && entry?.status === "pending_deletion" ? (
                      <PendingDeletion tenant={entry} owner={role === "owner"} />
                    ) : (
                      (children ?? <Outlet />)
                    )}
                  </>
                )}
              </Suspense>
            )}
          </main>
        </div>
        {/* an organisation's assistant: asks whether it is on, and draws nothing when it is not */}
        <Suspense fallback={null}>
          {tid && !installation && !loading && !foreign && entry?.status !== "pending_deletion" ? (
            entry ? (
              <AssistantGate key={tid} tid={tid} />
            ) : role === "operator" ? (
              // an operator who is not a member of the organisation
              <WhileSupported key={tid} tid={tid}>
                <AssistantGate tid={tid} />
              </WhileSupported>
            ) : null
          ) : null}
        </Suspense>
        <Suspense fallback={null}>
          {searching ? <Palette open={search} onClose={() => setSearch(false)} onShortcuts={() => setShortcuts(true)} /> : null}
          {listing ? <ShortcutList open={shortcuts} onClose={() => setShortcuts(false)} /> : null}
        </Suspense>
      </div>
    </DocumentTitleContext.Provider>
  );
}
