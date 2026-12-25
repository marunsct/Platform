// SPDX-License-Identifier: Apache-2.0
// The organisation's home: its apps first, then what the person may see of the organisation. The header comes from the
// person's own list of organisations, so that it does not wait for the record.
import { lazy, Suspense, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { AppWindow, FolderKanban, Mail, Pencil, Users } from "lucide-react";
import { useApp } from "../app/context";
import { externalPortal } from "../app/portalAddress";
import { LauncherSection } from "../app/Launcher";
import { queries, useCurrentTenant } from "../app/queries";
import { PageHeader, QueryView } from "../app/states";
import { Badge, Button, CardSkeleton, Seal, Skeleton } from "../ui";
import { t } from "../i18n";
import { statusLabel } from "../operator/status";

const WaitingApprovals = lazy(() => import("../app/WaitingApprovals").then((m) => ({ default: m.WaitingApprovals })));

// what the page can show a moment later is a chunk of its own: the copy button, and what administrators see
const admin = () => import("./OverviewAdmin");
const CopySlug = lazy(() => admin().then((m) => ({ default: m.CopySlug })));
const NeedsAttention = lazy(() => admin().then((m) => ({ default: m.NeedsAttention })));
const Activity = lazy(() => admin().then((m) => ({ default: m.Activity })));
const Facts = lazy(() => admin().then((m) => ({ default: m.Facts })));
const RenameDialog = lazy(() => admin().then((m) => ({ default: m.RenameDialog })));

function Stat({ label, value, to, tid, icon: Icon }: { label: string; value: number | string | undefined; to: string; tid: string; icon: typeof Users }) {
  return (
    <Link to={to} params={{ tid } as never} className="group rounded-md border border-border bg-bg-elevated p-4 shadow-soft transition-colors hover:border-border-strong">
      <div className="flex items-center gap-2 text-small text-fg-muted">
        <Icon className="size-3.5" aria-hidden /> {label}
      </div>
      <div className="tabular mt-2 text-display text-fg">{value ?? <Skeleton className="h-8 w-10" />}</div>
    </Link>
  );
}

export function OverviewPage() {
  const { ep } = useApp();
  const { tid, entry, canView, canManage, canEditTenant, role, loading } = useCurrentTenant();
  const tenant = useQuery(queries.tenant(ep, tid));
  // everyone who holds a seat, as the plan counts them; those who may not open the admin pages ask for the number alone
  const usage = useQuery({ ...queries.entitlements(ep, tid), enabled: canView });
  const count = useQuery({ ...queries.memberCount(ep, tid), enabled: !loading && !canView });
  const members = canView ? usage : count;
  const apps = useQuery({ ...queries.tenantApps(ep, tid), enabled: canView });
  const workspaces = useQuery({ ...queries.workspaces(ep, tid), enabled: canView });
  const invitations = useQuery({ ...queries.pendingInvitations(ep, tid), enabled: canView });
  const [renaming, setRenaming] = useState(false);

  // a record that is refused or missing stands for the whole page
  if (tenant.isError) {
    return (
      <QueryView query={tenant} forbidden="see this organisation">
        {() => null}
      </QueryView>
    );
  }
  // an operator's organisation may not be in their list: then the record is all there is to show it from
  const org = tenant.data ?? entry;
  // the organisation's own admins, while it is open: nobody else is asked about, so nothing new can be refused
  const administers = canManage && entry?.status === "active";

  const own = entry && externalPortal(entry);
  const portalLink = "inline-flex min-h-(--control-h) items-center rounded-sm border border-border-strong px-3 text-body font-medium text-fg hover:bg-bg-muted";

  return (
    <>
      <div className="flex items-start gap-3 [&_h1]:text-display">
        {org ? <Seal name={org.name} id={org.id} size="lg" className="mt-0.5" /> : null}
        <div className="min-w-0 flex-1">
          <PageHeader
            title={org?.name ?? ""}
            documentTitle="Overview"
            loading={!org}
            description={
              org ? (
                <span className="flex flex-wrap items-center gap-2">
                  {/* the copy button follows, in a place of its height */}
                  <span className="inline-flex min-h-(--control-h-sm) items-center">
                    <Suspense fallback={<span className="font-mono text-small">{org.slug}</span>}>
                      <CopySlug slug={org.slug} />
                    </Suspense>
                  </span>
                  <Badge tone={org.status === "active" ? "success" : "warning"}>{t(statusLabel(org.status))}</Badge>
                  {org.plan ? <Badge>{org.plan}</Badge> : null}
                  {role ? <Badge tone="accent">{t("you: {role}", { role: t(role) })}</Badge> : null}
                </span>
              ) : undefined
            }
            actions={
              <>
                {administers && own ? (
                  <a href={own} rel="noopener noreferrer" className={portalLink}>
                    {t("Open the portal")}
                  </a>
                ) : administers && entry ? (
                  <Link to="/o/$slug" params={{ slug: entry.slug }} className={portalLink}>
                    {t("Open the portal")}
                  </Link>
                ) : null}
                {canEditTenant ? (
                  <Button
                    icon={<Pencil className="size-3.5" />}
                    // renaming needs the record's version
                    disabled={!tenant.data}
                    onClick={() => setRenaming(true)}
                  >
                    {t("Rename")}
                  </Button>
                ) : null}
              </>
            }
          />
        </div>
      </div>
      <Suspense fallback={null}>
        <WaitingApprovals />
      </Suspense>
      <LauncherSection tid={tid} />
      {administers ? (
        <Suspense fallback={null}>
          <NeedsAttention tid={tid} />
        </Suspense>
      ) : null}
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        <Stat tid={tid} to="/t/$tid/members" icon={Users} label={t("Members")} value={members.isError ? "—" : canView ? usage.data?.usage.members : count.data} />
        {canView ? (
          <>
            <Stat tid={tid} to="/t/$tid/invitations" icon={Mail} label={t("Pending invitations")} value={invitations.isError ? "—" : invitations.data} />
            <Stat tid={tid} to="/t/$tid/apps" icon={AppWindow} label={t("Apps enabled")} value={apps.isError ? "—" : apps.data?.filter((a) => a.status === "enabled").length} />
            <Stat tid={tid} to="/t/$tid/workspaces" icon={FolderKanban} label={t("Workspaces")} value={workspaces.isError ? "—" : workspaces.data?.filter((w) => w.status === "active").length} />
          </>
        ) : null}
      </div>
      {administers ? (
        <Suspense fallback={<CardSkeleton className="mt-8" />}>
          <Activity tid={tid} />
        </Suspense>
      ) : null}
      {canView && tenant.data ? (
        <Suspense fallback={<CardSkeleton className="mt-6" />}>
          <Facts tenant={tenant.data} />
        </Suspense>
      ) : canView ? (
        <CardSkeleton className="mt-6" />
      ) : null}
      {renaming && tenant.data ? (
        <Suspense fallback={null}>
          <RenameDialog tenant={tenant.data} onClose={() => setRenaming(false)} />
        </Suspense>
      ) : null}
    </>
  );
}
