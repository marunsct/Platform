// SPDX-License-Identifier: Apache-2.0
// The filters, views and open records a page keeps in its address, so that a reload and a link keep them.
import { useNavigate, useSearch } from "@tanstack/react-router";

/**
 * The page's search parameters, and a change to some of them: one that is empty leaves the address, the others stay.
 * Changing them replaces the history entry and leaves the page where it is scrolled.
 */
export function usePageSearch<T extends object>(): [T, (changes: Partial<T>) => void] {
  const search: unknown = useSearch({ strict: false });
  const navigate = useNavigate();
  const change = (changes: Partial<T>) => {
    const next = (prev: object) => Object.fromEntries(Object.entries({ ...prev, ...changes }).filter(([, v]) => v !== undefined && v !== "" && v !== false));
    void navigate({ to: ".", search: next as never, replace: true, resetScroll: false });
  };
  return [search as T, change];
}
