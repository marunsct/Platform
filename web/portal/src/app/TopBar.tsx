// SPDX-License-Identifier: Apache-2.0
// The bar above the page: where it is (breadcrumbs; on a phone the page's name alone), finding things, and the
// organisation's apps. On a phone it also opens the navigation. It holds no heading.
import { useSyncExternalStore } from "react";
import { Link, useMatches } from "@tanstack/react-router";
import { useQueryClient, type QueryKey } from "@tanstack/react-query";
import { Menu as MenuIcon, Search } from "lucide-react";
import { AppsMenu } from "./Launcher";
import { trail } from "./nav";
import { useInOperatorArea, useNavTenant, useOrganisationName } from "./Rail";
import { keys, useCurrentTenant } from "./queries";
import { isMac } from "./shortcuts";
import type { App, RoleCollection, Tenant, User } from "../lib/types";
import { Breadcrumbs, Button, IconButton, Kbd, type Crumb } from "../ui";
import { t } from "../i18n";

/**
 * What a page has read under a key, without observing the query: an observer with no way to fetch would lend that to
 * the page's refetches.
 */
function useCached<T>(key: QueryKey): T | undefined {
  const cache = useQueryClient().getQueryCache();
  return useSyncExternalStore(
    // after the render that reports it: a query is made while the page renders
    (changed) => cache.subscribe(() => queueMicrotask(changed)),
    () => cache.find<T>({ queryKey: key, exact: true })?.state.data,
  );
}

/** The name of the record a page is about, from what the page itself reads: nothing is asked for it. */
function useRecordName(): string | undefined {
  const params = (useMatches().at(-1)?.params ?? {}) as { tenantId?: string; userId?: string; slug?: string; tid?: string; id?: string };
  const { tenantId = "", userId = "", slug = "", tid = "", id = "" } = params;
  const tenant = useCached<Tenant>(keys.tenant(tenantId));
  // the key of operator/api.ts, whose module is the operator area's chunk
  const user = useCached<User>(["operator", "user", userId]);
  const apps = useCached<App[]>(keys.apps);
  // the key of app/collections.tsx, which loads with the collections' pages
  const collection = useCached<RoleCollection>(["tenant", tid, "role-collections", id]);
  if (id) return collection?.name;
  if (tenantId) return tenant?.name;
  if (userId) return user?.display_name || user?.email || undefined;
  return slug ? (apps?.find((a) => a.slug === slug)?.name ?? slug) : undefined;
}

function Trail() {
  const routeId = useMatches().at(-1)?.routeId ?? "";
  const { tid, loading } = useCurrentTenant();
  const organisation = useOrganisationName();
  const record = useRecordName();
  const installation = useInOperatorArea();
  // an operator page shown to someone else is "Page not found": no way leads there
  if (routeId.startsWith("/operator") && !installation) return null;
  if (tid && loading) return null; // the organisation is not known yet
  const items: Crumb[] = trail(routeId, { tid, organisation, record }).map((s) => ({
    label: s.label,
    link: s.to
      ? ({ className, children }) => (
          <Link to={s.to} params={s.params as never} activeOptions={{ exact: true }} className={className}>
            {children}
          </Link>
        )
      : undefined,
  }));
  return items.length ? <Breadcrumbs items={items} className="max-md:[&_li:not(:last-child)]:hidden max-md:[&_li>svg]:hidden" /> : null;
}

export function TopBar({ onMenu, onSearch, onSearchIntent }: { onMenu: () => void; onSearch: () => void; onSearchIntent: () => void }) {
  const { tid } = useNavTenant();
  const installation = useInOperatorArea();
  const mac = isMac();
  return (
    <header className="sticky top-0 z-20 flex h-12 shrink-0 items-center gap-2 border-b border-border bg-bg-elevated px-(--gutter)">
      <IconButton label={t("Open menu")} tooltip={false} onClick={onMenu} className="-ml-2 md:hidden">
        <MenuIcon aria-hidden className="size-5" />
      </IconButton>
      <div className="min-w-0 flex-1">
        <Trail />
      </div>
      <Button
        onClick={onSearch}
        onPointerEnter={onSearchIntent}
        onFocus={onSearchIntent}
        aria-keyshortcuts={mac ? "Meta+K" : "Control+K"}
        className="text-fg-muted max-sm:w-(--control-h) max-sm:border-transparent max-sm:px-0"
        icon={<Search aria-hidden className="size-4" />}
      >
        <span className="max-sm:sr-only">{t("Search or jump to")}</span>
        <span aria-hidden className="ml-3 max-sm:hidden">
          <Kbd>{mac ? "⌘ K" : "Ctrl K"}</Kbd>
        </span>
      </Button>
      {/* app/AssistantGate.tsx puts its button here when the assistant is on */}
      <div id="assistant-slot" className="contents" />
      {/* the launcher's apps from any page of an organisation (access features §3.2) */}
      {!installation && tid ? <AppsMenu tid={tid} /> : null}
    </header>
  );
}
