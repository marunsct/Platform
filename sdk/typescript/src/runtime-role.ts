// SPDX-License-Identifier: Apache-2.0
/** Shared mode needs a database role that row-level security binds: checks for the role an app connects as. */

import type { Executor } from "./contract.js";

/** Row-level security does not bind the database role, so in shared mode it reads and writes every tenant's rows. */
export class RuntimeRoleError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "RuntimeRoleError";
  }
}

/**
 * Throws {@link RuntimeRoleError} when the role of a PostgreSQL connection is a superuser, has `BYPASSRLS`, or owns
 * `matura_tenant` (itself or as a member of the owner). Shared mode needs two roles: the owner of the tables for
 * migrations, the webhook handler and {@link Sync}, and another, which this checks, for the app's requests.
 */
export async function checkRuntimeRole(db: Executor): Promise<void> {
  const row = (await db.query(`SELECT current_user::text AS role, r.rolsuper AS superuser, r.rolbypassrls AS bypass,
    coalesce((SELECT pg_has_role(current_user, c.relowner, 'USAGE') FROM pg_class c
      WHERE c.oid = to_regclass('matura_tenant')), false) AS owner
    FROM pg_roles r WHERE r.rolname = current_user`, [])).rows?.[0];
  if (!row) throw new Error("the database did not say which role this is");
  const why = row["superuser"] ? "is a superuser" : row["bypass"] ? "has BYPASSRLS" : row["owner"] ? "owns matura_tenant" : "";
  if (why) {
    throw new RuntimeRoleError(`row-level security does not bind this database role: "${String(row["role"])}" ${why}; `
      + "connect the app as a role that owns no tables");
  }
}

/** The part of a `pg.Pool` the check uses. */
export interface RolePool {
  connect(): Promise<{ query(...args: never[]): Promise<unknown>; release(destroy?: boolean): void }>;
}

const checked = new WeakSet<object>();

/**
 * Checks the role of a pool that serves shared tenants once, and gives `report` the error when row-level security does
 * not bind it. It refuses nothing and never rejects. For the tenant clients, after a transaction that succeeded.
 */
export async function checkRoleOnce(pool: RolePool, report: (message: string, err: unknown) => void): Promise<void> {
  if (checked.has(pool)) return;
  checked.add(pool);
  try {
    const client = await pool.connect();
    try {
      await checkRuntimeRole(client as unknown as Executor);
    } finally {
      client.release();
    }
  } catch (err) {
    if (err instanceof RuntimeRoleError) report("matura: tenants are not kept apart by row-level security", err);
    else checked.delete(pool); // not known: the next transaction asks again
  }
}
