// SPDX-License-Identifier: Apache-2.0
// The person's own organisations: which one the portal opens by itself, and finding them by name, id or address name.
import type { MyTenant } from "../lib/types";

/** Above this many, the lists of organisations have a search. */
export const SEARCH_ABOVE = 7;

/** The organisation an address names, by id or else by slug. */
export function findOrganisation<T extends { id: string; slug: string }>(list: T[] | undefined, ref: string): T | undefined {
  return list?.find((t) => t.id === ref) ?? list?.find((t) => t.slug === ref);
}

/** Those whose name or slug holds what was typed. */
export function matching<T extends { name: string; slug: string }>(list: T[], typed: string): T[] {
  const q = typed.trim().toLowerCase();
  return q ? list.filter((t) => t.name.toLowerCase().includes(q) || t.slug.includes(q)) : list;
}

/**
 * The organisation to open without asking: the one remembered in this browser, else the one the server says was used
 * last, else the first. Only ever an active one: nobody is landed in a suspended or deleted organisation.
 */
export function preferred(list: MyTenant[], remembered: string | null): MyTenant | undefined {
  const open = list.filter((t) => t.status === "active");
  return open.find((t) => t.id === remembered) ?? open.find((t) => t.last_used) ?? open[0];
}
