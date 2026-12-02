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
import type { QueryClient, QueryKey } from "@tanstack/react-query";

export interface ListChange<T> {
  /** An item to put at the end. */
  add?: T;
  /** Each item as it becomes. */
  update?: (item: T) => T;
  /** Which items go. */
  remove?: (item: T) => boolean;
}

/**
 * Applies the change to the cached list and returns what undoes it. The list may have changed again by then (another
 * action of the same kind), so only this change is undone: what it added goes, what it changed or removed returns.
 * Items are told apart by their content. A list that is not cached is left alone.
 */
export async function optimisticList<T>(qc: QueryClient, key: QueryKey, { add, update, remove }: ListChange<T>): Promise<() => void> {
  await qc.cancelQueries({ queryKey: key, exact: true }); // a read under way would overwrite the change
  const before = qc.getQueryData<T[]>(key);
  if (!before) return () => {};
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
  qc.setQueryData<T[]>(key, after);
  return () => {
    qc.setQueryData<T[]>(key, (now) => {
      if (!now) return now;
      const added = add === undefined ? -1 : now.map((x) => same(x)).lastIndexOf(same(add));
      const back = now.filter((_, i) => i !== added).map((item) => changed.get(same(item)) ?? item);
      for (const { item, at } of removed) if (!back.some((x) => same(x) === same(item))) back.splice(at, 0, item);
      return back;
    });
  };
}
