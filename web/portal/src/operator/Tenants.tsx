// SPDX-License-Identifier: Apache-2.0
import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Building2, Plus, Search } from "lucide-react";
import { ErrorState, LoadingRows, PageHeader, formatDate } from "../app/states";
import { useDebounced } from "../app/useDebounced";
import { Badge, Button, EmptyState, Input, Select, Table, Td, Th, THead, Tr } from "../ui";
import { operatorKeys, useOperatorApi } from "./api";
import { NewTenantDialog } from "./NewTenant";
import { TENANT_STATUSES, TenantStatus, statusLabel } from "./status";

export function TenantsPage() {
  const api = useOperatorApi();
  const [search, setSearch] = useState("");
  const [status, setStatus] = useState("");
  const [creating, setCreating] = useState(false);
  const q = useDebounced(search.trim()); // the list is fetched when typing pauses
  const list = useInfiniteQuery({
    queryKey: operatorKeys.tenants(q, status),
    initialPageParam: "",
    queryFn: ({ pageParam }) => api.tenants({ q, status, cursor: pageParam }),
    getNextPageParam: (p) => p.next_cursor || undefined,
  });
  const tenants = list.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <>
      <PageHeader
        title="Tenants"
        description="Every organisation of this installation, by address name."
        actions={
          <Button variant="primary" icon={<Plus className="size-3.5" />} onClick={() => setCreating(true)}>
            New tenant
          </Button>
        }
      />
      <NewTenantDialog open={creating} onClose={() => setCreating(false)} />
      <div className="mb-3 flex flex-wrap gap-2">
        <div className="relative w-full max-w-xs">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-fg-subtle" aria-hidden />
          <Input aria-label="Search tenants" placeholder="Name or address name" value={search} onChange={(e) => setSearch(e.target.value)} className="pl-8" />
        </div>
        <Select aria-label="Status" value={status} onChange={(e) => setStatus(e.target.value)} className="w-48">
          <option value="">all but deleted</option>
          {TENANT_STATUSES.map((s) => (
            <option key={s} value={s}>
              {statusLabel(s)}
            </option>
          ))}
        </Select>
      </div>
      {list.isPending ? (
        <LoadingRows />
      ) : list.isError && !list.data ? (
        <ErrorState error={list.error} onRetry={() => void list.refetch()} />
      ) : tenants.length === 0 ? (
        <EmptyState icon={<Building2 />} title={q || status ? "No tenants match" : "No tenants yet"} />
      ) : (
        <>
          <Table>
            <THead>
              <tr>
                <Th>Tenant</Th>
                <Th>Status</Th>
                <Th className="hidden sm:table-cell">Plan</Th>
                <Th className="text-right">Members</Th>
                <Th className="hidden md:table-cell">Created</Th>
              </tr>
            </THead>
            <tbody>
              {tenants.map((t) => (
                <Tr key={t.id}>
                  <Td>
                    <Link to="/operator/tenants/$tenantId" params={{ tenantId: t.id }} className="font-medium text-accent hover:underline">
                      {t.name}
                    </Link>
                    <div className="font-mono text-xs text-fg-muted">{t.slug}</div>
                  </Td>
                  <Td>
                    <TenantStatus status={t.status} /> {t.awaiting_owner ? <Badge>waiting for its owner</Badge> : null}
                  </Td>
                  <Td className="hidden text-fg-muted sm:table-cell">{t.plan ?? "—"}</Td>
                  <Td className="text-right tabular-nums">{t.member_count}</Td>
                  <Td className="hidden text-fg-muted md:table-cell">{formatDate(t.created_at)}</Td>
                </Tr>
              ))}
            </tbody>
          </Table>
          {list.hasNextPage ? (
            <div className="mt-3 flex justify-center">
              <Button loading={list.isFetchingNextPage} onClick={() => void list.fetchNextPage()}>
                Load more
              </Button>
            </div>
          ) : null}
          {list.isError ? <p className="mt-3 text-center text-xs text-danger">Couldn't load more. Try again.</p> : null}
        </>
      )}
    </>
  );
}
