// SPDX-License-Identifier: Apache-2.0
/** The permissions of an app's roles, for tokens that carry `perms_ref` instead of `perms` (contract §2). */

import type { Transaction } from "./feed.js";
import type { RolePermissions } from "./tokens.js";

/** How long the role table is kept in memory, in milliseconds. */
const ROLES_TTL_MS = 60_000;

/**
 * Reads the permissions of the app's roles from `matura_app_role` and keeps them for 60 seconds:
 * `new Verifier({ …, rolePermissions: rolePermissions(transaction) })`, with the transaction {@link Sync} uses. Roles are
 * the app's, not a tenant's: with contract tables in every tenant's storage, any one that is kept current will do.
 */
export function rolePermissions(transaction: Transaction, opts: { now?: () => number } = {}): RolePermissions {
  const now = opts.now ?? Date.now;
  let held: Map<string, string[]> | undefined;
  let readAt = 0;
  let reading: Promise<Map<string, string[]>> | undefined; // the others wait for the answer instead of asking too
  const read = async (): Promise<Map<string, string[]>> => {
    const res = await transaction((db) => db.query("SELECT name, permissions FROM matura_app_role WHERE status = 'active'", []));
    if (!res.rows) throw new Error("the executor returned no rows");
    // an array in PostgreSQL, JSON text in SQLite
    held = new Map(res.rows.map((r) => {
      const p = r["permissions"];
      return [String(r["name"]), ((typeof p === "string" ? JSON.parse(p) : p) as unknown[]).map(String)];
    }));
    readAt = now();
    return held;
  };
  return async (roles) => {
    const table = held && now() - readAt < ROLES_TTL_MS
      ? held
      : await (reading ??= read().finally(() => { reading = undefined; }));
    return roles.flatMap((r) => table.get(r) ?? []);
  };
}
