// SPDX-License-Identifier: Apache-2.0
// One tenant as operator scope sees it. Nothing here reads what is the tenant's own business (members, invitations,
// grants, workspaces, its audit log): that needs support access (spec §5.3).
import type { ReactNode } from "react";
import { Link, useParams } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { ArrowLeft } from "lucide-react";
import { useApp } from "../app/context";
import { keys } from "../app/queries";
import { Card, PageHeader, QueryView, formatDate } from "../app/states";
import type { Tenant } from "../lib/types";
import { TenantStatus } from "./status";
import { TenantSecurity } from "./TenantSecurity";
import { OwnerInvitation } from "./OwnerInvitation";
import { TenantActions } from "./TenantActions";
import { TenantSupport } from "./TenantSupport";
import { TenantPlacements, TenantUsage } from "./TenantUsage";

function Record({ tenant: t }: { tenant: Tenant }) {
  const rows: [string, ReactNode][] = [
    ["Status", <TenantStatus status={t.status} />],
    ...(t.status_reason ? [["Reason", t.status_reason] as [string, ReactNode]] : []),
    ...(t.purge_after ? [["Purge date", new Date(t.purge_after).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" })] as [string, ReactNode]] : []),
    ["Plan", t.plan ?? "none"],
    ["Kind", t.kind],
    ["Default data placement", t.data_mode_default],
    ["Created", formatDate(t.created_at)],
    ["Tenant id", <span className="font-mono text-xs select-all">{t.id}</span>],
  ];
  return (
    <Card>
      <dl className="divide-y divide-border">
        {rows.map(([k, v]) => (
          <div key={k} className="flex items-center justify-between gap-4 px-4 py-3">
            <dt className="text-fg-muted">{k}</dt>
            <dd className="min-w-0 text-right break-words text-fg">{v}</dd>
          </div>
        ))}
      </dl>
    </Card>
  );
}

export function TenantDetailPage() {
  const { ep } = useApp();
  const tid = useParams({ strict: false, select: (p: { tenantId?: string }) => p.tenantId ?? "" });
  const tenant = useQuery({ queryKey: keys.tenant(tid), queryFn: () => ep.tenant(tid) });
  return (
    <>
      <Link to="/operator/tenants" className="mb-3 inline-flex items-center gap-1 text-[13px] text-fg-muted hover:text-fg">
        <ArrowLeft className="size-3.5" aria-hidden /> Tenants
      </Link>
      <QueryView query={tenant}>
        {(t) => (
          <>
            <PageHeader title={t.name} description={<span className="font-mono text-xs">{t.slug}</span>} actions={<TenantActions tenant={t} />} />
            <Record tenant={t} />
            {t.awaiting_owner ? <OwnerInvitation tenant={t} /> : null}
            <TenantSupport tenant={t} />
            <TenantUsage tid={t.id} editable={t.status !== "deleted"} />
            <TenantPlacements tid={t.id} />
            {t.status === "deleted" ? null : <TenantSecurity tid={t.id} />}
          </>
        )}
      </QueryView>
    </>
  );
}
