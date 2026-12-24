// SPDX-License-Identifier: Apache-2.0
// Every organisation, searched and filtered by what the address says (?q=, ?status=).
import { useState } from "react";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";
import { Building2, Plus } from "lucide-react";
import { useCommand } from "../app/commands";
import { ErrorState, PageHeader, formatDate } from "../app/states";
import { Badge, Button, DataTable, EmptyState, FilterBar, InfiniteList, Seal, StatusBadge, TableSkeleton, type Column } from "../ui";
import { operatorKeys, useOperatorApi, type TenantSummary } from "./api";
import { NewTenantDialog } from "./NewTenant";
import { TENANT_STATUSES, statusLabel } from "./status";

const columns: Column<TenantSummary>[] = [
  {
    id: "tenant",
    header: "Organisation",
    priority: 1,
    cell: (t) => (
      <span className="flex items-center gap-2.5">
        <Seal name={t.name} id={t.id} />
        <span className="min-w-0">
          <Link to="/operator/tenants/$tenantId" params={{ tenantId: t.id }} className="font-medium text-accent-text hover:underline">
            {t.name}
          </Link>
          <span className="block font-mono text-caption font-normal text-fg-muted">{t.slug}</span>
        </span>
      </span>
    ),
  },
  {
    id: "status",
    header: "Status",
    cell: (t) => (
      <span className="inline-flex flex-wrap gap-1">
        <StatusBadge kind="tenant" status={t.status} /> {t.awaiting_owner ? <Badge>waiting for its owner</Badge> : null}
      </span>
    ),
  },
  { id: "plan", header: "Plan", className: "text-fg-muted", cell: (t) => t.plan ?? "—" },
  { id: "members", header: "Members", align: "right", className: "tabular-nums", cell: (t) => t.member_count },
  { id: "created", header: "Created", className: "text-fg-muted", cell: (t) => formatDate(t.created_at) },
];

export function TenantsPage() {
  const api = useOperatorApi();
  const navigate = useNavigate();
  const { q = "", status = "" } = useSearch({ strict: false }) as { q?: string; status?: string };
  const [creating, setCreating] = useState(false);
  useCommand({ id: "tenant.new", label: "New organisation", run: () => setCreating(true) });
  const list = useInfiniteQuery({
    queryKey: operatorKeys.tenants(q, status),
    initialPageParam: "",
    queryFn: ({ pageParam }) => api.tenants({ q, status, cursor: pageParam }),
    getNextPageParam: (p) => p.next_cursor || undefined,
    placeholderData: keepPreviousData,
  });
  return (
    <>
      <PageHeader
        title="Organisations"
        description="Every organisation of this installation, by address name."
        actions={
          <Button variant="primary" icon={<Plus className="size-3.5" />} onClick={() => setCreating(true)}>
            New organisation
          </Button>
        }
      />
      <NewTenantDialog open={creating} onClose={() => setCreating(false)} />
      <FilterBar
        values={{ q, status }}
        onChange={(search) => void navigate({ to: "/operator/tenants", search, replace: true })}
        fields={[
          { type: "search", name: "q", label: "Search organisations", placeholder: "Name or address name" },
          {
            type: "select",
            name: "status",
            label: "Status",
            options: [{ value: "", label: "all but deleted" }, ...TENANT_STATUSES.map((s) => ({ value: s, label: statusLabel(s) }))],
          },
        ]}
      />
      <InfiniteList
        query={list}
        items={(d) => d.pages.flatMap((p) => p.items)}
        skeleton={<TableSkeleton columns={columns.map((c) => c.header)} />}
        renderError={(error, retry) => <ErrorState error={error} onRetry={retry} />}
        empty={
          q || status ? (
            <EmptyState icon={<Building2 />} title="No organisation matches" />
          ) : (
            <EmptyState icon={<Building2 />} title="No organisations yet" action={<Button onClick={() => setCreating(true)}>Create an organisation</Button>} />
          )
        }
      >
        {(tenants) => <DataTable label="Organisations" columns={columns} rows={tenants} rowKey={(t) => t.id} />}
      </InfiniteList>
    </>
  );
}
