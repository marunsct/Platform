// SPDX-License-Identifier: Apache-2.0
// Reading some of an organisation's people: those a page names by id, what those hold, and those found by typing. Never
// all of them: there may be tens of thousands. Only the pages' own chunks import this module.
import { useState } from "react";
import { keepPreviousData, queryOptions, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { useApp } from "./context";
import { keys, paged, ROWS } from "./queries";
import { useDebounced } from "./useDebounced";
import { everyPage, type Endpoints } from "../lib/endpoints";
import type { Counted, Grant, GrantQuery, Member } from "../lib/types";

export function memberName(m: Pick<Member, "display_name" | "email" | "user_id">): string {
  return m.display_name || m.email || m.user_id.slice(0, 8);
}

/** The most ids one request names. */
const IDS = 100;

/** The ids once each, in groups that one request may name. */
export function idGroups(ids: (string | null | undefined)[]): string[][] {
  const all = [...new Set(ids.filter((id): id is string => !!id))].sort();
  return Array.from({ length: Math.ceil(all.length / IDS) }, (_, i) => all.slice(i * IDS, (i + 1) * IDS));
}

type Cached = Member[] | Counted<Member> | { pages: Counted<Member>[] } | number | undefined;
const cached = (d: Cached): Member[] => (typeof d !== "object" ? [] : Array.isArray(d) ? d : "pages" in d ? d.pages.flatMap((p) => p.items) : (d.items ?? []));

/**
 * The members with these ids, one request a group: a page that loads more adds a group and asks for that one alone.
 * Whoever another list has shown is known at once.
 */
export function useMembersById(tid: string, groups: string[][]) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const asked = useQueries({
    queries: groups.map((ids) => ({
      queryKey: [...keys.members(tid), "ids", ids.join()],
      queryFn: () => ep.members(tid, { user_id: ids.join(), limit: String(IDS) }).then((r) => r.items),
    })),
  });
  const byId = new Map<string, Member>();
  if (groups.length) for (const [, data] of qc.getQueriesData<Cached>({ queryKey: keys.members(tid) })) for (const m of cached(data)) byId.set(m.user_id, m);
  for (const q of asked) for (const m of q.data ?? []) byId.set(m.user_id, m);
  return { byId, pending: asked.some((q) => q.isPending), error: asked.find((q) => q.error)?.error ?? null };
}

/** The app roles of the people of each group, by person; someone whose roles have not been read is not in it. */
export function useGrantsOf(tid: string, groups: string[][]): Map<string, Grant[]> {
  const { ep } = useApp();
  const asked = useQueries({
    queries: groups.map((ids) => ({
      queryKey: [...keys.grants(tid), "of", ids.join()],
      queryFn: () => everyPage<Grant>(ep.client, `/v1/tenants/${encodeURIComponent(tid)}/grants`, { user_id: ids.join() }).then((r) => r.items),
    })),
  });
  const held = new Map<string, Grant[]>();
  asked.forEach((q, i) => {
    if (!q.data) return;
    for (const id of groups[i]!) held.set(id, []);
    for (const g of q.data) if (g.status === "active") held.get(g.subject_id)?.push(g);
  });
  return held;
}

/** An organisation's grants of one kind, a page at a time. */
export const grantPages = (ep: Endpoints, tid: string, filter: Pick<GrantQuery, "app" | "earlier_rule">) =>
  paged([...keys.grants(tid), "list", filter], (cursor) => ep.grants(tid, { ...filter, limit: ROWS, cursor }));

const found = (ep: Endpoints, tid: string, q: string) =>
  queryOptions({
    queryKey: [...keys.members(tid), "search", q],
    queryFn: () => ep.members(tid, { q, status: "active", limit: "20", count: "true" }),
  });

/** Active members found by typing, for a Combobox: search is what it takes besides its options. */
export function useMemberSearch(tid: string, enabled: boolean) {
  const { ep } = useApp();
  const [typed, setTyped] = useState("");
  const q = useDebounced(typed.trim());
  const first = useQuery({ ...found(ep, tid, ""), enabled });
  const list = useQuery({ ...found(ep, tid, q), enabled, placeholderData: keepPreviousData });
  return {
    members: list.data?.items ?? [],
    /** How many active members there are in all. */
    total: first.data?.count,
    search: { onSearch: setTyped, loading: list.isFetching || typed.trim() !== q, more: !!list.data?.next_cursor },
  };
}
