// SPDX-License-Identifier: Apache-2.0
import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Search, Users } from "lucide-react";
import { ErrorState, LoadingRows, PageHeader } from "../app/states";
import { useDebounced } from "../app/useDebounced";
import { Button, EmptyState, Input, Table, Td, Th, THead, Tr } from "../ui";
import { USERS_PAGE, operatorKeys, useOperatorApi } from "./api";
import { UserBadges, userName } from "./user";

export function UsersPage() {
  const api = useOperatorApi();
  const [search, setSearch] = useState("");
  const q = useDebounced(search.trim()); // the list is fetched when typing pauses
  const list = useInfiniteQuery({
    queryKey: operatorKeys.users(q),
    initialPageParam: "",
    queryFn: ({ pageParam }) => api.users(q, pageParam),
    // the server pages by id: a full page may have more after it
    getNextPageParam: (page) => (page.length === USERS_PAGE ? page[page.length - 1]!.id : undefined),
  });
  const users = list.data?.pages.flat() ?? [];
  return (
    <>
      <PageHeader title="Users" description="Every account of this installation, oldest first." />
      <div className="relative mb-3 w-full max-w-xs">
        <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-fg-subtle" aria-hidden />
        <Input aria-label="Search users" placeholder="Name or email" value={search} onChange={(e) => setSearch(e.target.value)} className="pl-8" />
      </div>
      {list.isPending ? (
        <LoadingRows />
      ) : list.isError && !list.data ? (
        <ErrorState error={list.error} onRetry={() => void list.refetch()} />
      ) : users.length === 0 ? (
        <EmptyState icon={<Users />} title={q ? "No users match" : "No users yet"} />
      ) : (
        <>
          <Table>
            <THead>
              <tr>
                <Th>User</Th>
                <Th>Status</Th>
              </tr>
            </THead>
            <tbody>
              {users.map((u) => (
                <Tr key={u.id}>
                  <Td className="py-2">
                    <Link to="/operator/users/$userId" params={{ userId: u.id }} className="font-medium text-accent hover:underline">
                      {userName(u)}
                    </Link>
                    {u.display_name && u.email ? <div className="text-xs text-fg-muted">{u.email}</div> : null}
                  </Td>
                  <Td>
                    <span className="flex flex-wrap gap-1">
                      <UserBadges user={u} />
                    </span>
                  </Td>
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
