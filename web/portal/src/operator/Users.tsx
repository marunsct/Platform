// SPDX-License-Identifier: Apache-2.0
// Every account, searched by what the address says (?q=).
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";
import { Users } from "lucide-react";
import { ErrorState, PageHeader, formatDateTime } from "../app/states";
import type { User } from "../lib/types";
import { Avatar, DataTable, EmptyState, FilterBar, InfiniteList, TableSkeleton, type Column } from "../ui";
import { USERS_PAGE, operatorKeys, useOperatorApi } from "./api";
import { UserBadges, userName } from "./user";

const columns: Column<User>[] = [
  {
    id: "user",
    header: "User",
    priority: 1,
    cell: (u) => (
      <span className="flex items-center gap-2.5 py-1">
        <Avatar name={userName(u)} id={u.id} />
        <span className="min-w-0">
          <Link to="/operator/users/$userId" params={{ userId: u.id }} className="font-medium text-accent-text hover:underline">
            {userName(u)}
          </Link>
          {u.display_name && u.email ? <span className="block text-caption font-normal text-fg-muted">{u.email}</span> : null}
        </span>
      </span>
    ),
  },
  {
    id: "status",
    header: "Status",
    cell: (u) => (
      <span className="inline-flex flex-wrap gap-1">
        <UserBadges user={u} />
      </span>
    ),
  },
  { id: "changed", header: "Last changed", className: "text-fg-muted", cell: (u) => formatDateTime(u.updated_at) },
];

export function UsersPage() {
  const api = useOperatorApi();
  const navigate = useNavigate();
  const { q = "" } = useSearch({ strict: false }) as { q?: string };
  const list = useInfiniteQuery({
    queryKey: operatorKeys.users(q),
    initialPageParam: "",
    queryFn: ({ pageParam }) => api.users(q, pageParam),
    // the server pages by id: a full page may have more after it
    getNextPageParam: (page) => (page.length === USERS_PAGE ? page[page.length - 1]!.id : undefined),
    placeholderData: keepPreviousData,
  });
  return (
    <>
      <PageHeader title="Users" description="Every account of this installation, oldest first." />
      <FilterBar
        values={{ q }}
        onChange={(search) => void navigate({ to: "/operator/users", search, replace: true })}
        fields={[{ type: "search", name: "q", label: "Search users", placeholder: "Name or email" }]}
      />
      <InfiniteList
        query={list}
        items={(d) => d.pages.flat()}
        skeleton={<TableSkeleton columns={columns.map((c) => c.header)} />}
        renderError={(error, retry) => <ErrorState error={error} onRetry={retry} />}
        empty={<EmptyState icon={<Users />} title={q ? "No users match" : "No users yet"} />}
      >
        {(users) => <DataTable label="Users" columns={columns} rows={users} rowKey={(u) => u.id} />}
      </InfiniteList>
    </>
  );
}
