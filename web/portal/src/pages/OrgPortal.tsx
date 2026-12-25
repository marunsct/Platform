// SPDX-License-Identifier: Apache-2.0
// An organisation's portal, /o/<name>: the apps the member may open, with the organisation's branding
// (docs/review/2026-11-30-portals-roles-linking.md §1.2, screen U1). It reads the Portal API, as an organisation's
// own portal does.
import { lazy, Suspense, useId, useState } from "react";
import { useParams } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { AppWindow, ExternalLink } from "lucide-react";
import { portalQueries, supportAddress } from "../app/branding";
import { useApp } from "../app/context";
import { AppIcon, launchHref } from "../app/Launcher";
import { NotMember } from "../app/NotMember";
import { findOrganisation } from "../app/organisations";
import { PendingDeletion } from "../app/PendingDeletion";
import { useTenants } from "../app/queries";
import { ErrorState, Forbidden } from "../app/states";
import { ApiError } from "../lib/api";
import type { PortalApp } from "../lib/types";
import { Badge, EmptyState, Input, PageHeader, Skeleton } from "../ui";
import { t } from "../i18n";

const WaitingApprovals = lazy(() => import("../app/WaitingApprovals").then((m) => ({ default: m.WaitingApprovals })));

/** Above this many apps, the grid has a search. */
const SEARCH_APPS_ABOVE = 8;

const grid = "grid gap-3 sm:grid-cols-2 lg:grid-cols-3";
// one height for a tile and its skeleton, so that nothing moves when the apps arrive
const card = "flex h-full min-h-40 flex-col items-start gap-2 rounded-md border border-border bg-bg-elevated p-4 text-body shadow-soft";

function Tile({ app }: { app: PortalApp }) {
  // the Portal API lists only apps that can be opened; the address is checked as the launcher checks it
  const href = launchHref({ ...app, launchable: true });
  const isolationId = useId();
  const body = (
    <>
      <span className="flex w-full items-center gap-3">
        <AppIcon item={app} />
        <span className="min-w-0 flex-1 truncate font-medium text-fg">{app.name}</span>
        {app.state === "setting-up" ? <Badge tone="warning">{t("being set up")}</Badge> : null}
      </span>
      {app.description ? <span className="block w-full truncate text-small text-fg-muted">{app.description}</span> : null}
      {app.roles.length ? <span className="block w-full truncate text-caption text-fg-muted">{app.roles.join(", ")}</span> : null}
      {/* how the app keeps organisations apart, with the date of its evidence: the plain words, never a colour alone */}
      {app.isolation ? (
        <span id={isolationId} className="block w-full text-caption text-fg-muted">
          {t("Separation between organisations: {level}", { level: app.isolation.short })}
        </span>
      ) : null}
    </>
  );
  return href ? (
    <li>
      <a href={href} rel="noopener noreferrer" className={`${card} transition-colors hover:border-border-strong`} aria-label={t("Open {app}", { app: app.name })} aria-describedby={app.isolation ? isolationId : undefined}>
        {body}
        {/* the whole tile is the link: this only shows that it opens */}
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

function Tiles() {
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

function Apps({ apps }: { apps: PortalApp[] }) {
  const [typed, setTyped] = useState("");
  const q = typed.trim().toLowerCase();
  const shown = q ? apps.filter((a) => `${a.name}\n${a.description ?? ""}`.toLowerCase().includes(q)) : apps;
  return (
    <div className="flex flex-col gap-3">
      {apps.length > SEARCH_APPS_ABOVE ? (
        <div className="flex max-w-form flex-col gap-1.5">
          <Input type="search" aria-label={t("Search apps")} placeholder={t("Search apps")} value={typed} onChange={(e) => setTyped(e.target.value)} />
          <p role="status" className={shown.length ? "sr-only" : "text-small text-fg-muted"}>
            {shown.length ? t("Apps shown: {n}", { n: shown.length }) : t("No app matches your search.")}
          </p>
        </div>
      ) : null}
      <ul aria-label={t("Apps")} className={grid} hidden={!shown.length}>
        {shown.map((a) => (
          <Tile key={a.app} app={a} />
        ))}
      </ul>
    </div>
  );
}

export function OrgPortalPage() {
  const { ep } = useApp();
  const slug = useParams({ strict: false, select: (p) => (p as { slug?: string }).slug ?? "" });
  const organisation = findOrganisation(useTenants().data, slug);
  const closed = organisation?.status === "pending_deletion";
  const info = useQuery({ ...portalQueries.info(ep, slug), enabled: !closed });
  const apps = useQuery({ ...portalQueries.apps(ep, slug), enabled: !closed });

  if (organisation && closed) return <PendingDeletion tenant={organisation} owner={organisation.tenant_role === "owner"} />;
  const error = info.error ?? apps.error;
  if (error) {
    // someone else's organisation and one that does not exist get the same answer
    if (error instanceof ApiError && error.notFound) return <NotMember key={slug} />;
    const retry = () => {
      void info.refetch();
      void apps.refetch();
    };
    return (
      <>
        <PageHeader title={t("Your apps")} />
        {error instanceof ApiError && error.forbidden ? <Forbidden error={error} what="open this portal" /> : <ErrorState error={error} onRetry={retry} />}
      </>
    );
  }
  const name = info.data?.organisation.name ?? organisation?.name ?? t("this organisation");
  const support = supportAddress(info.data?.organisation.support_url);
  return (
    <>
      <PageHeader title={t("Your apps")} description={info.data?.organisation.welcome || undefined} />
      <Suspense fallback={null}>
        <WaitingApprovals slug={slug} />
      </Suspense>
      {!apps.data || !info.data ? (
        <Tiles />
      ) : apps.data.length ? (
        <Apps key={slug} apps={apps.data} />
      ) : (
        <EmptyState
          icon={<AppWindow />}
          title={t("No apps yet")}
          ask="empty"
          action={
            support ? (
              <a href={support} rel="noopener noreferrer" className="inline-flex min-h-(--control-h) items-center rounded-sm border border-border-strong px-3 text-body font-medium text-fg hover:bg-bg-muted">
                {t("Contact support")}
              </a>
            ) : undefined
          }
        >
          {t("You have no access to an app in {organisation}. Ask one of its admins.", { organisation: name })}
        </EmptyState>
      )}
    </>
  );
}
