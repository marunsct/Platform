// SPDX-License-Identifier: Apache-2.0
// The launcher (access features §3): the apps of an organisation the person may open, as the first section of the
// organisation's home and as the "Apps" menu. Data (useLauncher, launchHref) is kept apart from the markup so that the
// redesign restyles the markup alone.
import { Link, useSearch } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { AppWindow, ExternalLink, LayoutGrid } from "lucide-react";
import { useApp } from "./context";
import { keys, useCurrentTenant } from "./queries";
import { ErrorState } from "./states";
import type { LauncherItem } from "../lib/types";
import { Badge, Button, Card, EmptyState, InlineAlert, Menu, Seal, Skeleton } from "../ui";
import { t } from "../i18n";

export const launcherKey = (tid: string) => ["tenant", tid, "launcher"] as const;

/** The organisation's launcher; it follows role changes, so it is read again whenever the page is. */
export function useLauncher(tid: string, enabled = true) {
  const { ep } = useApp();
  return useQuery({ queryKey: launcherKey(tid), queryFn: () => ep.launcher(tid), enabled: enabled && !!tid, staleTime: 0 });
}

/**
 * The address a tile opens: only an http(s) address of a launchable app that is ready, or Matura's own launch address
 * on this origin (`/v1/launch?t=…`, which records the organisation and sends the browser on), else none.
 */
export function launchHref(it: LauncherItem): string | undefined {
  if (!it.launchable || it.state === "setting-up" || !it.url) return undefined;
  return /^https?:\/\//i.test(it.url) || /^\/v1\/launch\?t=[A-Za-z0-9_.%-]+$/.test(it.url) ? it.url : undefined;
}

/** Why the launch address sent the person back (`?launch=`), in words; the app is in `?open=`. */
const launchReasons = (): Record<string, string> => ({
  expired: t("The link you followed had expired."),
  used: t("The link you followed was used already."),
  not_a_member: t("You are not a member of this organisation any more."),
  tenant_inactive: t("This organisation is suspended or being deleted."),
  app_unavailable: t("You cannot open this app here now: it was switched off, or you no longer hold a role in it."),
});

/**
 * The launch address could not open an app (an expired or used link, or access that changed): ask again, with one
 * click on a fresh link, or say why it cannot be opened. Shown above the tiles while `?open=` is in the address.
 */
function LaunchAgain({ items, org }: { items: LauncherItem[]; org: string }) {
  const { open, launch } = useSearch({ strict: false }) as { open?: string; launch?: string };
  if (!open) return null;
  const item = items.find((it) => it.app === open);
  const href = item ? launchHref(item) : undefined;
  const why = (launch && launchReasons()[launch]) || "";
  return href && item ? (
    <InlineAlert
      className="mb-4"
      title={t("Open {app} in {organisation}?", { app: item.name, organisation: org })}
      actions={
        <a href={href} rel="noopener noreferrer" className="inline-flex h-(--control-h-sm) items-center gap-1.5 rounded-sm bg-accent px-3 text-small font-medium text-accent-fg hover:bg-accent-hover">
          {t("Open {app}", { app: item.name })} <ExternalLink className="size-3" aria-hidden />
        </a>
      }
    >
      {why}
    </InlineAlert>
  ) : (
    <InlineAlert className="mb-4" tone="warning" title={t("You cannot open {app} here now.", { app: open })}>
      {why}
    </InlineAlert>
  );
}

/** An app's mark: its data: image when it has one, else the first letter of its name in the app's identity colour. */
export function AppIcon({ item, size = "md" }: { item: Pick<LauncherItem, "app" | "icon" | "name">; size?: "sm" | "row" | "md" }) {
  if (item.icon && /^data:image\/(png|svg\+xml|webp);base64,/i.test(item.icon)) {
    return <img src={item.icon} alt="" className={`${{ sm: "size-5", row: "size-7", md: "size-10" }[size]} shrink-0 rounded-sm object-contain`} />;
  }
  return <Seal name={item.name} id={item.app} size={({ sm: "sm", row: "md", md: "lg" } as const)[size]} />;
}

const grid = "grid gap-3 sm:grid-cols-2 lg:grid-cols-3";
// one height for a card and its skeleton, so that nothing moves when the apps arrive
const card = "flex h-full min-h-40 flex-col items-start gap-2 rounded-md border border-border bg-bg-elevated p-4 text-body shadow-soft";

function Tile({ item, tid, manager }: { item: LauncherItem; tid: string; manager: boolean }) {
  const href = launchHref(item);
  const body = (
    <>
      <span className="flex w-full items-center gap-3">
        <AppIcon item={item} />
        <span className="min-w-0 flex-1 truncate font-medium text-fg">{item.name}</span>
        {item.state === "setting-up" ? <Badge tone="warning">{t("being set up")}</Badge> : null}
      </span>
      {item.description ? <span className="block w-full truncate text-small text-fg-muted">{item.description}</span> : null}
      {item.roles.length ? <span className="block w-full truncate text-caption text-fg-muted">{item.roles.join(", ")}</span> : null}
      {!item.launchable ? (
        <span className="block text-small text-fg-muted">
          {t("This app has no launch address; the installation's operators set it in the app's manifest.")}{" "}
          {manager ? (
            <Link to="/t/$tid/apps" params={{ tid }} className="text-accent-text underline">
              {t("Manage app access")}
            </Link>
          ) : null}
        </span>
      ) : null}
    </>
  );
  return href ? (
    <li>
      <a href={href} rel="noopener noreferrer" className={`${card} transition-colors hover:border-border-strong`} aria-label={t("Open {app}", { app: item.name })}>
        {body}
        {/* the whole card is the link: this only shows that it opens */}
        <span aria-hidden className="mt-auto inline-flex h-(--control-h-sm) items-center gap-1.5 rounded-sm border border-border px-2.5 text-small font-medium text-fg">
          {t("Open")} <ExternalLink className="size-3" />
        </span>
      </a>
    </li>
  ) : (
    <li aria-disabled="true" className={`${card} bg-bg-subtle`}>
      {body}
    </li>
  );
}

function LauncherSkeleton() {
  return (
    <div role="group" aria-busy="true" aria-label={t("Loading")} className={grid}>
      {[0, 1, 2].map((i) => (
        <div key={i} className={card}>
          <Skeleton className="size-10" />
          <Skeleton className="h-3.5 w-2/3" />
          <Skeleton className="h-3.5 w-1/3" />
        </div>
      ))}
    </div>
  );
}

/** "Your apps": the first section of the organisation's home. */
export function LauncherSection({ tid }: { tid: string }) {
  const { canManage, entry } = useCurrentTenant();
  const launcher = useLauncher(tid);
  const org = entry?.name ?? t("this organisation");
  return (
    <section aria-labelledby="launcher-title" className="mb-8">
      <h2 id="launcher-title" className="mb-3 text-heading text-fg">
        {t("Your apps")}
      </h2>
      {launcher.isPending ? (
        <LauncherSkeleton />
      ) : launcher.isError ? (
        <ErrorState error={launcher.error} onRetry={() => void launcher.refetch()} />
      ) : (
        <>
          <LaunchAgain items={launcher.data} org={org} />
          {launcher.data.length === 0 ? (
            <LauncherEmpty tid={tid} manager={canManage} org={org} />
          ) : (
            <ul aria-label={t("Apps")} className={grid}>
              {launcher.data.map((it) => (
                <Tile key={it.app} item={it} tid={tid} manager={canManage} />
              ))}
            </ul>
          )}
        </>
      )}
    </section>
  );
}

function LauncherEmpty({ tid, manager, org }: { tid: string; manager: boolean; org: string }) {
  const { ep } = useApp();
  // whether any app is enabled tells "no apps yet" from "no role in any"
  const apps = useQuery({ queryKey: keys.tenantApps(tid), queryFn: () => ep.tenantApps(tid) });
  const enabled = apps.data?.some((a) => a.status === "enabled");
  if (apps.isPending) return <LauncherSkeleton />;
  return enabled ? (
    <Card className="p-4 text-body text-fg-muted">
      {manager ? (
        <>
          {t("You have no role in any app here yet.")}{" "}
          <Link to="/t/$tid/apps" params={{ tid }} className="text-accent-text underline">
            {t("Manage app access")}
          </Link>
        </>
      ) : (
        t("You have no role in any app here. Ask an admin of {organisation}.", { organisation: org })
      )}
    </Card>
  ) : (
    <EmptyState
      icon={<AppWindow />}
      title={t("No apps yet")}
      ask="empty"
      action={
        manager ? (
          <Link to="/t/$tid/apps" params={{ tid }} className="rounded-sm text-body text-accent-text hover:underline">
            {t("Enable an app")}
          </Link>
        ) : undefined
      }
    >
      {manager ? t("Enable an app for this organisation, and its members can open it here.") : t("When {organisation} enables apps for you, they appear here.", { organisation: org })}
    </EmptyState>
  );
}

/** The "Apps" menu of the top bar: the same apps, from any page of an organisation. Nothing is asked until it is opened. */
export function AppsMenu({ tid }: { tid: string }) {
  if (!tid) return null;
  return (
    <Menu
      label={t("Apps")}
      align="end"
      trigger={({ open, toggle }) => (
        <Button variant="ghost" onClick={toggle} aria-expanded={open} aria-haspopup="menu" icon={<LayoutGrid className="size-4" aria-hidden />}>
          <span className="max-sm:sr-only">{t("Apps")}</span>
        </Button>
      )}
    >
      {(close) => <AppsMenuItems tid={tid} close={close} />}
    </Menu>
  );
}

function AppsMenuItems({ tid, close }: { tid: string; close: () => void }) {
  const launcher = useLauncher(tid);
  const items = (launcher.data ?? []).filter((it) => it.launchable);
  if (items.length === 0) return <p className="px-2 py-1.5 text-[13px] text-fg-muted">{launcher.isPending ? t("Loading…") : t("No apps to open here.")}</p>;
  return (
    <>
      {items.map((it) => {
        const href = launchHref(it);
        return href ? (
          <a key={it.app} role="menuitem" href={href} rel="noopener noreferrer" onClick={close} className="flex h-8 items-center gap-2 rounded px-2 text-[13px] text-fg-muted hover:bg-bg-muted hover:text-fg">
            <AppIcon item={it} size="sm" /> <span className="flex-1 truncate">{it.name}</span> <ExternalLink className="size-3 text-fg-subtle" aria-hidden />
          </a>
        ) : (
          <span key={it.app} role="menuitem" aria-disabled="true" className="flex h-8 items-center gap-2 px-2 text-[13px] text-fg-subtle">
            <AppIcon item={it} size="sm" /> {t("{app} (being set up)", { app: it.name })}
          </span>
        );
      })}
    </>
  );
}
