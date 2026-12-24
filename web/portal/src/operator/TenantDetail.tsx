// SPDX-License-Identifier: Apache-2.0
// One tenant as operator scope sees it. Nothing here reads what is the tenant's own business (members, invitations,
// grants, workspaces, its audit log): that needs support access (spec §5.3). Every section reads by the id in the
// address at once, without waiting for the record.
import { Link, useParams } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { ArrowLeft } from "lucide-react";
import { useApp } from "../app/context";
import { queries } from "../app/queries";
import { LoadingRows, PageHeader, QueryView, formatDate, formatDateTime } from "../app/states";
import type { Tenant } from "../lib/types";
import { Card, DescriptionList, Seal, StatusBadge, type Description } from "../ui";
import { operatorKeys } from "./api";
import { TenantSecurity } from "./TenantSecurity";
import { OwnerInvitation } from "./OwnerInvitation";
import { useTenantActions } from "./TenantActions";
import { TenantSupport } from "./TenantSupport";
import { TenantPlacements, TenantUsage } from "./TenantUsage";

/** The tenant's sign-up links, counted: the links themselves are the tenant's own. */
function useSignupCounts(tid: string) {
  const { ep } = useApp();
  return useQuery({ queryKey: operatorKeys.signupCounts(tid), queryFn: () => ep.adminSignupCounts(tid), enabled: !!tid });
}

function Record({ tenant: t }: { tenant: Tenant }) {
  const signup = useSignupCounts(t.id).data;
  const rows: Description[] = [
    ...(t.status_reason ? [{ label: "Reason", value: t.status_reason }] : []),
    ...(t.purge_after ? [{ label: "Purge date", value: formatDateTime(t.purge_after) }] : []),
    { label: "Plan", value: t.plan ?? "none" },
    { label: "Kind", value: t.kind },
    { label: "Default data placement", value: t.data_mode_default },
    { label: "Created", value: formatDate(t.created_at) },
    { label: "Organisation id", value: <span className="select-all">{t.id}</span>, mono: true, copy: t.id },
    { label: "Sign-up links that work", value: signup ? signup.active_links : "—" },
    { label: "Members who joined by sign-up link", value: signup ? signup.members : "—" },
  ];
  return (
    <Card>
      <DescriptionList items={rows} />
    </Card>
  );
}

export function TenantDetailPage() {
  const { ep } = useApp();
  const tid = useParams({ strict: false, select: (p: { tenantId?: string }) => p.tenantId ?? "" });
  return <Content key={tid} tid={tid} ep={ep} />;
}

function Content({ tid, ep }: { tid: string; ep: ReturnType<typeof useApp>["ep"] }) {
  useSignupCounts(tid); // asked for at once, beside the record
  const tenant = useQuery(queries.tenant(ep, tid));
  const t = tenant.data;
  const actions = useTenantActions(t);
  return (
    <>
      <Link to="/operator/tenants" className="mb-3 inline-flex items-center gap-1 text-body text-fg-muted hover:text-fg">
        <ArrowLeft className="size-3.5" aria-hidden /> Organisations
      </Link>
      {t ? (
        <PageHeader
          title={t.name}
          description={
            <div className="flex flex-wrap items-center gap-2">
              <Seal name={t.name} id={t.id} />
              <span className="font-mono text-small">{t.slug}</span>
              <StatusBadge kind="tenant" status={t.status} />
            </div>
          }
          secondary={actions.secondary}
          actions={actions.primary}
        />
      ) : tenant.isPending ? (
        <PageHeader title="" loading />
      ) : null}
      {actions.dialogs}
      {tenant.isError && !t ? (
        <QueryView query={tenant}>{() => null}</QueryView>
      ) : (
        <div className="grid gap-8 xl:grid-cols-[minmax(0,22rem)_minmax(0,1fr)] xl:items-start">
          <div className="flex min-w-0 flex-col gap-8">
            {t ? <Record tenant={t} /> : <LoadingRows />}
            {t?.awaiting_owner ? <OwnerInvitation tenant={t} /> : null}
          </div>
          <div className="flex min-w-0 flex-col gap-8">
            <TenantSupport tid={tid} tenant={t} />
            <TenantUsage tid={tid} editable={!!t && t.status !== "deleted"} />
            <TenantPlacements tid={tid} />
            {t?.status === "deleted" ? null : <TenantSecurity tid={tid} />}
          </div>
        </div>
      )}
    </>
  );
}
