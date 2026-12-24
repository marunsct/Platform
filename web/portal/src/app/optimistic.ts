// SPDX-License-Identifier: Apache-2.0
// Changing a list on the screen before the server answers (docs/review/2026-11-29-portal-redesign.md §8.3):
//
//   useMutation({
//     mutationFn: (w) => ep.renameWorkspace(tid, w.id, w.name),
//     onMutate: (w) => optimisticList<Workspace>(qc, keys.workspaces(tid), { update: (x) => (x.id === w.id ? { ...x, name: w.name } : x) }),
//     onError: (e, _w, rollback) => { rollback?.(); toast.error("Couldn't rename", errorText(e)); },
//     onSettled: () => qc.invalidateQueries({ queryKey: keys.workspaces(tid) }),
//   });
//
// Never for what returns a secret, deletes for good, or changes the caller's own access.
import type { InfiniteData, QueryClient, QueryKey } from "@tanstack/react-query";

export interface ListChange<T> {
  /** An item to put at the end. */
  add?: T;
  /** Each item as it becomes. */
  update?: (item: T) => T;
  /** Which items go. */
  remove?: (item: T) => boolean;
}

/** The list with the change made, and what undoes it in a list that may have changed again by then. */
function changeList<T>(before: T[], { add, update, remove }: ListChange<T>): { after: T[]; undo: (now: T[]) => T[] } {
  const same = JSON.stringify;
  const changed = new Map<string, T>(); // what an item became, to the item it was
  const removed: { item: T; at: number }[] = [];
  const after: T[] = [];
  before.forEach((item, at) => {
    if (remove?.(item)) return void removed.push({ item, at });
    const next = update ? update(item) : item;
    if (next !== item) changed.set(same(next), item);
    after.push(next);
  });
  if (add !== undefined) after.push(add);
  const undo = (now: T[]) => {
    const added = add === undefined ? -1 : now.map((x) => same(x)).lastIndexOf(same(add));
    const back = now.filter((_, i) => i !== added).map((item) => changed.get(same(item)) ?? item);
    for (const { item, at } of removed) if (!back.some((x) => same(x) === same(item))) back.splice(at, 0, item);
    return back;
  };
  return { after, undo };
}

/**
 * Applies the change to the cached list and returns what undoes it. The list may have changed again by then (another
 * action of the same kind), so only this change is undone: what it added goes, what it changed or removed returns.
 * Items are told apart by their content. A list that is not cached is left alone.
 */
export async function optimisticList<T>(qc: QueryClient, key: QueryKey, change: ListChange<T>): Promise<() => void> {
  await qc.cancelQueries({ queryKey: key, exact: true }); // a read under way would overwrite the change
  const before = qc.getQueryData<T[]>(key);
  if (!before) return () => {};
  const { after, undo } = changeList(before, change);
  qc.setQueryData<T[]>(key, after);
  return () => void qc.setQueryData<T[]>(key, (now) => now && undo(now));
}

type Pages<T> = InfiniteData<{ items: T[] }>;

/**
 * optimisticList for what the server gives page by page: the change is made in every cached list under the key,
 * whatever its filters, and in the plain lists there. What is added goes to the end of the first page, where it is seen.
 */
export async function optimisticPages<T>(qc: QueryClient, key: QueryKey, { add, ...change }: ListChange<T>): Promise<() => void> {
  await qc.cancelQueries({ queryKey: key });
  const undos: (() => void)[] = [];
  for (const [k, data] of qc.getQueriesData<T[] | Pages<T>>({ queryKey: key })) {
    if (Array.isArray(data)) {
      undos.push(await optimisticList<T>(qc, k, change));
    } else if (data?.pages) {
      const made = data.pages.map((p, i) => changeList(p.items, i || add === undefined ? change : { ...change, add }));
      const put = (d: Pages<T>, to: (items: T[], i: number) => T[]): Pages<T> => ({ ...d, pages: d.pages.map((p, i) => ({ ...p, items: to(p.items, i) })) });
      qc.setQueryData<Pages<T>>(k, put(data, (_, i) => made[i]!.after));
      undos.push(() => void qc.setQueryData<Pages<T>>(k, (now) => now && put(now, (items, i) => made[i]?.undo(items) ?? items)));
    }
  }
  return () => undos.forEach((undo) => undo());
}
