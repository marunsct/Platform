// SPDX-License-Identifier: Apache-2.0
/**
 * The `matura_*` contract tables and the version rule that keeps them current (contract §3, §5).
 *
 * Every change, from a webhook, the change feed, a snapshot or a token, goes through {@link Contract.apply}, which
 * keeps a row only when its `version` is newer than the stored one. Order and duplicates therefore do not matter.
 *
 * The database is abstracted as an {@link Executor} with positional placeholders (`$1, $2…` for PostgreSQL, `?` for
 * SQLite). The caller owns the transaction: run `apply` inside one, so the inbox row, the upserts and the hooks commit
 * together.
 */

import type { SnapshotIndex, TenantLeft } from "./feed.js";
import type { Principal } from "./principal.js";
import { POSTGRES_SHARED_RLS_SQL, POSTGRES_SQL, SQLITE_SQL } from "./sql.js";

export const CONTRACT_VERSION = "matura.contract.v1";

/** The most rows one {@link Contract.pruneInbox} deletes. */
export const PRUNE_BATCH = 10_000;

export type Dialect = "postgresql" | "sqlite";

/** What a query returns. `rows` is needed only for reads ({@link Contract.cursor}). node-postgres fits as is. */
export interface QueryResult {
  rowCount: number | null;
  rows?: Record<string, unknown>[];
}

/** A database connection (inside a transaction) that runs one statement with positional parameters. */
export interface Executor {
  query(sql: string, params: unknown[]): Promise<QueryResult>;
}

/** One SQL statement with its positional parameters. */
export interface Statement {
  sql: string;
  params: unknown[];
}

/** A CloudEvents envelope as Matura sends it (contract §5). */
export interface MaturaEvent {
  id?: string;
  type?: string;
  data?: { object?: string; version?: number | string; [k: string]: unknown } | null;
  [k: string]: unknown;
}

/** The event lacks a field the contract needs (answer 400; nothing was written). */
export class InvalidEvent extends Error {
  readonly status = 400;
  constructor(message: string) {
    super(message);
    this.name = "InvalidEvent";
  }
}

export type Hook = (db: Executor, event: MaturaEvent) => unknown | Promise<unknown>;

function stripComments(sql: string): string {
  return sql
    .split("\n")
    .filter((l) => !l.trimStart().startsWith("--"))
    .join("\n");
}

// matura_user's primary key is its only unique one. Naming it as the conflict target would make PostgreSQL ask that the
// new row be visible, which in shared mode a user is not before the membership that follows (see the RLS policies).
const NO_TARGET = "";

/** The contract DDL as separate statements. `rls` adds the shared-mode policies (PostgreSQL only). */
export function ddl(dialect: Dialect, opts: { rls?: boolean } = {}): string[] {
  let sql: string;
  if (dialect === "postgresql") sql = stripComments(POSTGRES_SQL) + (opts.rls ? stripComments(POSTGRES_SHARED_RLS_SQL) : "");
  else if (dialect === "sqlite") sql = stripComments(SQLITE_SQL);
  else throw new Error(`contract tables for ${String(dialect)} ship in docs/contract/sql; use postgresql or sqlite here`);
  return sql
    .split(";")
    .map((s) => s.trim())
    .filter((s) => s.length > 0);
}

type Params = Record<string, unknown>;

/** Once a placement is applied, data_mode is the placement's (it has its own version), not the tenant's default. */
const KEEP_PLACED_MODE = { data_mode: "CASE WHEN t.placement_version > 0 THEN t.data_mode ELSE excluded.data_mode END" };

/** Turn `:name` placeholders into the dialect's positional ones. */
function compile(pg: boolean, sql: string, named: Params): Statement {
  const params: unknown[] = [];
  const out = sql.replace(/(?<![:\w]):([a-z_][a-z0-9_]*)/g, (_m, name: string) => {
    if (!(name in named)) throw new Error(`no parameter ${name}`);
    params.push(named[name]);
    return pg ? `$${params.length}` : "?";
  });
  return { sql: out, params };
}

const UUID = /^[0-9a-f]{8}-?([0-9a-f]{4}-?){3}[0-9a-f]{12}$/i;

class DialectValues {
  constructor(readonly pg: boolean) {}

  id(v: unknown): string | null {
    if (v === undefined || v === null || v === "") return null;
    if (this.pg && !UUID.test(String(v))) throw new InvalidEvent(`not a UUID: ${String(v)}`);
    return String(v);
  }

  ts(v: unknown): string {
    if (v === undefined || v === null) return new Date().toISOString();
    const d = v instanceof Date ? v : new Date(String(v));
    if (Number.isNaN(d.getTime())) throw new InvalidEvent(`not a timestamp: ${String(v)}`);
    return d.toISOString();
  }

  arr(v: unknown): unknown {
    const list = Array.isArray(v) ? v.map(String) : [];
    return this.pg ? list : JSON.stringify(list);
  }

  bool(v: unknown): boolean | number {
    const b = Boolean(v);
    return this.pg ? b : b ? 1 : 0;
  }
}

function req(p: Record<string, unknown>, key: string, obj: string): unknown {
  const v = p[key];
  if (v === undefined || v === null) throw new InvalidEvent(`the ${obj} in this event has no ${key}`);
  return v;
}

function opt(v: unknown): unknown {
  return v === undefined ? null : v;
}

/**
 * Applies Matura changes to the contract tables, and runs the app's hooks in the same transaction.
 *
 * `on(objectOrType, hook)` registers a hook for an object (`"membership"`), an exact event type
 * (`"matura.tenant.deleting"`) or every event (`"*"`); hooks receive `(db, event)`.
 */
export class Contract {
  readonly dialect: Dialect;
  private readonly d: DialectValues;
  private readonly hooks = new Map<string, Hook[]>();

  constructor(dialect: Dialect = "postgresql") {
    if (dialect !== "postgresql" && dialect !== "sqlite") throw new Error(`unsupported dialect ${String(dialect)}`);
    this.dialect = dialect;
    this.d = new DialectValues(dialect === "postgresql");
  }

  on(key: string, hook: Hook): Hook {
    const list = this.hooks.get(key) ?? [];
    list.push(hook);
    this.hooks.set(key, list);
    return hook;
  }

  private q(sql: string, named: Params): Statement {
    return compile(this.d.pg, sql, named);
  }

  private upsert(table: string, key: string[], cols: Params, setsOverride: Record<string, string> = {}): Statement {
    const names = Object.keys(cols);
    const sets = names.filter((c) => !key.includes(c)).map((c) => `${c} = ${setsOverride[c] ?? `excluded.${c}`}`).join(", ");
    return this.q(
      `INSERT INTO ${table} AS t (${names.join(", ")}) VALUES (${names.map((c) => ":" + c).join(", ")}) ` +
        `ON CONFLICT (${key.join(", ")}) DO UPDATE SET ${sets} WHERE t.version < excluded.version`,
      cols,
    );
  }

  private placeholder(table: string, cols: Params, key: string): Statement {
    const names = Object.keys(cols);
    return this.q(
      `INSERT INTO ${table} (${names.join(", ")}) VALUES (${names.map((c) => ":" + c).join(", ")}) ` +
        `ON CONFLICT ${key ? `(${key}) ` : ""}DO NOTHING`,
      cols,
    );
  }

  private tenantStub(tid: unknown): Statement {
    const d = this.d;
    return this.placeholder("matura_tenant", {
      id: d.id(tid), slug: String(tid), name: String(tid), kind: "company", status: "active", plan: null,
      data_mode: "shared", version: 0, updated_at: d.ts(null),
    }, "id");
  }

  private userStub(uid: unknown): Statement {
    const d = this.d;
    return this.placeholder("matura_user", {
      id: d.id(uid), email: null, email_verified: d.bool(false), display_name: null, locale: null, kind: "human",
      status: "active", version: 0, updated_at: d.ts(null),
    }, NO_TARGET);
  }

  /** The SQL that applies one event (CloudEvents envelope as Matura sends it). Throws {@link InvalidEvent}. */
  statements(event: MaturaEvent): Statement[] {
    const d = this.d;
    const data = (event.data && typeof event.data === "object" ? event.data : {}) as Record<string, unknown>;
    const obj = typeof data["object"] === "string" ? data["object"] : "";
    const version = Math.trunc(Number(data["version"] || 0)) || 0;
    const raw = obj ? data[obj] : undefined;
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) return [];
    const p = raw as Record<string, unknown>;
    const typ = typeof event.type === "string" ? event.type : "";
    const r = (k: string) => req(p, k, obj);

    switch (obj) {
      case "tenant":
        return [this.upsert("matura_tenant", ["id"], {
          id: d.id(r("id")), slug: r("slug"), name: r("name"), kind: p["kind"] ?? "company", status: r("status"),
          plan: opt(p["plan"]), data_mode: p["data_mode"] || p["data_mode_default"] || "shared",
          version, updated_at: d.ts(p["updated_at"]),
        }, KEEP_PLACED_MODE)];
      case "workspace":
        return [this.tenantStub(r("tenant_id")), this.upsert("matura_workspace", ["id"], {
          id: d.id(r("id")), tenant_id: d.id(p["tenant_id"]), name: r("name"), status: r("status"),
          is_default: d.bool(p["is_default"]), version, updated_at: d.ts(p["updated_at"]),
        })];
      case "user":
        return [this.upsert("matura_user", ["id"], {
          id: d.id(r("id")), email: opt(p["email"]), email_verified: d.bool(p["email_verified"]),
          display_name: opt(p["display_name"]), locale: opt(p["locale"]), kind: p["kind"] ?? "human",
          status: r("status"), version, updated_at: d.ts(p["updated_at"]),
        })];
      case "membership":
        return [this.tenantStub(r("tenant_id")), this.userStub(r("user_id")),
          this.upsert("matura_membership", ["tenant_id", "user_id"], {
            tenant_id: d.id(p["tenant_id"]), user_id: d.id(p["user_id"]), tenant_role: r("tenant_role"),
            status: r("status"), joined_at: d.ts(p["joined_at"]), version, updated_at: d.ts(p["updated_at"]),
          })];
      case "grant": {
        const stubs = [this.tenantStub(r("tenant_id"))];
        if (p["workspace_id"]) {
          stubs.push(this.placeholder("matura_workspace", {
            id: d.id(p["workspace_id"]), tenant_id: d.id(p["tenant_id"]), name: String(p["workspace_id"]),
            status: "active", is_default: d.bool(false), version: 0, updated_at: d.ts(null),
          }, "id"));
        }
        return [...stubs, this.upsert("matura_role_grant", ["id"], {
          id: d.id(r("id")), tenant_id: d.id(p["tenant_id"]), workspace_id: d.id(p["workspace_id"]),
          subject_type: r("subject_type"), subject_id: d.id(r("subject_id")), role: r("role"), status: r("status"),
          version, updated_at: d.ts(p["updated_at"]),
        })];
      }
      case "app_role": {
        const nested = p["role"];
        const role = (nested && typeof nested === "object" && !Array.isArray(nested) ? nested : p) as Record<string, unknown>;
        const name = req(role, "name", "app_role");
        const out: Statement[] = [];
        const prev = p["previous_name"];
        if (prev) {
          // renamed in Matura: grants follow, as they do there
          // only grants older than the rename: a late rename leaves a new role that reuses the name alone
          out.push(this.q("UPDATE matura_role_grant SET role = :new WHERE role = :old AND version < :version",
            { new: name, old: prev, version }));
          // the old name is gone as of this version, even if its creation arrives later
          out.push(this.upsert("matura_app_role", ["name"], {
            name: prev, description: null, permissions: d.arr([]), is_default: d.bool(false), status: "deleted",
            version, updated_at: d.ts(null),
          }));
        }
        out.push(this.upsert("matura_app_role", ["name"], {
          name, description: opt(role["description"]), permissions: d.arr(role["permissions"]),
          is_default: d.bool(role["is_default"]), status: typ.endsWith(".deleted") ? "deleted" : "active", version,
          updated_at: d.ts(null),
        }));
        return out;
      }
      case "placement": // versioned on its own: matura_tenant.placement_version
        return [this.tenantStub(r("tenant_id")), this.q(
          "UPDATE matura_tenant SET data_mode = :mode, placement_version = :version " +
            "WHERE id = :id AND placement_version < :version",
          { mode: r("mode"), version, id: d.id(r("tenant_id")) },
        )];
      default:
        return []; // tenant_app, app_manifest, ping: hooks only
    }
  }

  /**
   * Rows a verified token can create (just-in-time, contract §5). They are written only when missing, with version 0,
   * so the next event or feed read (always a higher version) fills in what a token lacks.
   */
  fromPrincipal(principal: Principal): Statement[] {
    const d = this.d;
    if (!principal.tenantId) return [];
    const now = d.ts(null);
    const tid = principal.tenantId;
    return [
      this.placeholder("matura_tenant", {
        id: d.id(tid), slug: principal.tenantSlug || tid, name: principal.tenantSlug || tid, kind: "company",
        status: "active", plan: null, data_mode: principal.placementMode || "shared", version: 0, updated_at: now,
      }, "id"),
      this.placeholder("matura_user", {
        id: d.id(principal.userId), email: principal.email || null, email_verified: d.bool(principal.emailVerified),
        display_name: principal.name, locale: null, kind: principal.kind, status: "active",
        version: 0, updated_at: now,
      }, NO_TARGET),
      this.placeholder("matura_membership", {
        tenant_id: d.id(tid), user_id: d.id(principal.userId), tenant_role: principal.tenantRoles[0] ?? "member",
        status: "active", joined_at: now, version: 0, updated_at: now,
      }, "tenant_id, user_id"),
    ];
  }

  /** Create the contract tables (idempotent) and record the contract version. */
  async create(db: Executor, opts: { rls?: boolean } = {}): Promise<void> {
    for (const stmt of ddl(this.dialect, opts)) await db.query(stmt, []);
  }

  /**
   * Apply one event and run its hooks, in the caller's transaction. Returns false for an event id already applied
   * (`matura_inbox`). Throws {@link InvalidEvent} before writing anything when the event lacks a needed field.
   */
  async apply(db: Executor, event: MaturaEvent, opts: { dedupe?: boolean } = {}): Promise<boolean> {
    const stmts = this.statements(event);
    if ((opts.dedupe ?? true) && event.id) {
      const s = this.q("INSERT INTO matura_inbox (event_id, received_at) VALUES (:id, :t) ON CONFLICT (event_id) DO NOTHING",
        { id: String(event.id), t: this.d.ts(null) });
      const res = await db.query(s.sql, s.params);
      if (!res.rowCount) return false;
    }
    for (const s of stmts) await db.query(s.sql, s.params);
    const data = event.data && typeof event.data === "object" ? event.data : {};
    const obj = typeof data.object === "string" ? data.object : "";
    const typ = typeof event.type === "string" ? event.type : "";
    for (const hook of [...(this.hooks.get(obj) ?? []), ...(this.hooks.get(typ) ?? []), ...(this.hooks.get("*") ?? [])]) {
      await hook(db, event);
    }
    return true;
  }

  /** Write the just-in-time rows for a verified token (see {@link fromPrincipal}). */
  async applyPrincipal(db: Executor, principal: Principal): Promise<void> {
    for (const s of this.fromPrincipal(principal)) await db.query(s.sql, s.params);
  }

  /** The stored change-feed cursor, or null before the first sync. Needs `rows` from the executor. */
  async cursor(db: Executor, stream = "changes"): Promise<string | null> {
    const s = this.q("SELECT cursor FROM matura_sync_cursor WHERE stream = :s", { s: stream });
    const res = await db.query(s.sql, s.params);
    const row = res.rows?.[0];
    if (!row) return null;
    const v = row["cursor"] ?? Object.values(row)[0];
    return v === undefined || v === null ? null : String(v);
  }

  async saveCursor(db: Executor, cursor: string, stream = "changes"): Promise<void> {
    const s = this.q(
      "INSERT INTO matura_sync_cursor (stream, cursor, synced_at) VALUES (:s, :c, :t) " +
        "ON CONFLICT (stream) DO UPDATE SET cursor = excluded.cursor, synced_at = excluded.synced_at",
      { s: stream, c: cursor, t: this.d.ts(null) },
    );
    await db.query(s.sql, s.params);
  }

  /**
   * Forget event ids processed more than `days` ago (the feed and the version rule cover anything older), at most
   * {@link PRUNE_BATCH} of them; returns how many. `Sync.catchUp` and `TenantSync.catchUp` call it, at most once an
   * hour.
   */
  async pruneInbox(db: Executor, days = 7): Promise<number> {
    const cutoff = new Date(Date.now() - days * 86_400_000).toISOString();
    const s = this.q("DELETE FROM matura_inbox WHERE event_id IN "
      + "(SELECT event_id FROM matura_inbox WHERE received_at < :c LIMIT :n)", { c: cutoff, n: PRUNE_BATCH });
    return (await db.query(s.sql, s.params)).rowCount ?? 0;
  }

  // --- repairing after a snapshot (contract §7) ---------------------------------------------------------------------
  //
  // What a snapshot cannot carry as rows: a role deleted, and a tenant that turned the app off or was deleted, while
  // the app was not reading the feed (its cursor expired). After the whole snapshot is applied the app gives the
  // tenants that left the events they missed (applyLeft) and marks deleted every role, and every tenant, the index
  // does not name (reconcile).

  /** `column` is one of a list of text values bound as one parameter, however long the list ({@link listParam}). */
  private inList(column: string, param: string): string {
    return this.d.pg ? `(${column}::text = ANY(CAST(:${param} AS text[])))` : `(${column} IN (SELECT value FROM json_each(:${param})))`;
  }

  private listParam(values: string[]): unknown {
    return this.d.pg ? values : JSON.stringify(values);
  }

  /**
   * Give the tenants that left (entries of the index's `tenants_left`) the events they missed, with their hooks
   * ({@link leftEvents}). A tenant the app does not hold needs nothing. Needs `rows` from the executor.
   */
  async applyLeft(db: Executor, app: string, left: TenantLeft[]): Promise<void> {
    const ids = left.map((l) => String(l.tenant?.["id"] ?? "").toLowerCase()).filter(Boolean);
    if (!ids.length) return;
    const s = this.q(`SELECT id, version FROM matura_tenant WHERE ${this.inList("id", "ids")}`, { ids: this.listParam(ids) });
    const held = new Map<string, number>();
    for (const row of (await db.query(s.sql, s.params)).rows ?? []) held.set(String(row["id"]).toLowerCase(), Number(row["version"]));
    for (const l of left) {
      const local = held.get(String(l.tenant?.["id"] ?? "").toLowerCase());
      if (local === undefined) continue;
      for (const e of leftEvents(app, l, local)) await this.apply(db, e);
    }
  }

  /**
   * After a whole snapshot was applied: every role the index does not name is deleted and the active grants of a
   * deleted role revoked; every tenant the app holds that the index names neither as having the app nor as having
   * left (`listed` holds both) is marked deleted and its `matura.tenant.deleted` hooks run. Only rows not newer than
   * the index's `as_of_version` are touched; an index without one changes nothing. Run it in one transaction.
   */
  async reconcile(db: Executor, index: SnapshotIndex, listed: string[]): Promise<void> {
    const asOf = Number(index.as_of_version ?? 0);
    if (!(asOf > 0)) return;
    const names = index.roles.map((r) => r["name"]).filter((n): n is string => typeof n === "string" && n !== "");
    const now = this.d.ts(null);
    for (const s of [
      this.q(`UPDATE matura_app_role SET status = 'deleted', updated_at = :t WHERE status <> 'deleted' AND version <= :v `
        + `AND NOT ${this.inList("name", "names")}`, { t: now, v: asOf, names: this.listParam(names) }),
      this.q("UPDATE matura_role_grant SET status = 'revoked', updated_at = :t WHERE status = 'active' AND version <= :v "
        + "AND role IN (SELECT name FROM matura_app_role WHERE status = 'deleted')", { t: now, v: asOf }),
    ]) await db.query(s.sql, s.params);
    const stale = this.q("SELECT id, slug, name, kind, status, plan, data_mode, version FROM matura_tenant "
      + `WHERE status <> 'deleted' AND version <= :v AND NOT ${this.inList("id", "ids")}`,
    { v: asOf, ids: this.listParam(listed.map((i) => i.toLowerCase())) });
    const gone = (await db.query(stale.sql, stale.params)).rows ?? [];
    for (const row of gone) {
      const id = String(row["id"]).toLowerCase();
      const version = Number(row["version"]);
      const mark = this.q("UPDATE matura_tenant SET status = 'deleted' WHERE id = :id", { id: row["id"] });
      await db.query(mark.sql, mark.params);
      await this.apply(db, {
        id: snapshotEventId("tenant.deleted", id, version), type: "matura.tenant.deleted", subject: `tenants/${id}`,
        tenantid: id, data: { object: "tenant", version, tenant: { ...row, id, version, status: "deleted" } },
      });
    }
  }
}

function snapshotEventId(what: string, id: string, version: number): string {
  return `matura-snapshot:${what}:${id}:${version}`;
}

/**
 * The events a tenant that left implies, built from its row and switch as they are now, with their versions, so the
 * version rule keeps them from undoing anything newer. Their ids are made from those versions: the inbox runs their
 * hooks once even when a bootstrap is repeated. `local` is the version of the tenant's row the app holds (undefined:
 * it holds none, and needs nothing).
 */
export function leftEvents(app: string, left: TenantLeft, local: number | undefined): MaturaEvent[] {
  const t = left.tenant ?? {};
  const id = String(t["id"] ?? "").toLowerCase();
  if (local === undefined || !id) return [];
  const out: MaturaEvent[] = [];
  const status = String(t["status"] ?? "");
  const version = Number(t["version"] ?? 0);
  if ((status === "deleting" || status === "deleted") && version > local) {
    out.push({ id: snapshotEventId(`tenant.${status}`, id, version), type: `matura.tenant.${status}`, subject: `tenants/${id}`,
      tenantid: id, data: { object: "tenant", version, tenant: t } });
  }
  if (left.app_status === "disabled") {
    const v = Number(left.app_version ?? 0);
    out.push({ id: snapshotEventId("tenant_app.disabled", id, v), type: "matura.tenant_app.disabled",
      subject: `tenants/${id}/apps/${app}`, tenantid: id,
      data: { object: "tenant_app", version: v, tenant_app: { tenant_id: id, app, version: v } } });
  }
  return out;
}

/** Every tenant id an index names: those that have the app and those that left. */
export function listedIn(index: { tenants?: string[] | null; tenants_left?: TenantLeft[] }): string[] {
  const out = (index.tenants ?? []).map((t) => String(t).toLowerCase());
  for (const l of index.tenants_left ?? []) if (l.tenant?.["id"]) out.push(String(l.tenant["id"]).toLowerCase());
  return out;
}
