// SPDX-License-Identifier: Apache-2.0
/**
 * Keeping the contract tables current in every tenant's storage (technical specification §7.8, contract §7).
 *
 * In `schema` and `database` mode the `matura_*` tables live in each tenant's storage, so one feed has many
 * destinations. {@link TenantSync} takes every change, from the feed or a webhook, to the storage of the tenant it is
 * about, as the role that owns the tables. The SDK does not depend on `pg`: give it `pg.Client`.
 *
 * - Each storage keeps its own place in the feed (`matura_sync_cursor`, stream `changes`). It moves only when every
 *   change up to it is in that storage, so a storage that cannot be written (unreachable, suspended, not migrated, a
 *   hook that fails) gets the same changes again later, and holds nobody else back.
 * - A storage without that place, and a tenant a storage has no full copy of (stream `copy:<tenant>`, which names
 *   where the copy was made, so storage that moved is copied again), gets the tenant's snapshot.
 * - A change is written only to the storage of the tenant it names, and a tenant's own storage that holds another
 *   tenant's rows is refused.
 * - Webhooks are acknowledged even when a storage cannot be written: {@link TenantSync.catchUp} brings it up to date.
 *   Run it at start-up and at least hourly.
 */

import { createHash } from "node:crypto";

import { InvalidEvent, type Contract, type Executor, type MaturaEvent, type QueryResult } from "./contract.js";
import { PRUNE_BATCH, listedIn } from "./contract.js";
import { withoutRetry } from "./errors.js";
import {
  CursorExpired, MaturaAPIError, PRUNE_BATCHES, PRUNE_EVERY_MS, snapshotEvents, type MaturaAPI, type Placement,
  type Snapshot, type SnapshotIndex,
} from "./feed.js";
import type { Revocations } from "./revocations.js";
import { LOGIN_DELAYS_MS, RoutingError, classify, refusedLogin, routeOf, sslOf, type Route } from "./tenant.js";

/** The part of a `pg` client the sync uses. */
export interface PgConnection {
  connect(): Promise<unknown>;
  query(text: string, values?: unknown[]): Promise<any>;
  end(): Promise<unknown>;
  on(event: "error" | "end", listener: (err?: Error) => void): unknown;
}

export interface TenantSyncOptions {
  api: MaturaAPI;
  /** The app's slug. */
  app: string;
  /**
   * Carries the app's hooks: they run in the transaction of the storage being written, once for each storage that gets
   * the event (a change of the app's roles reaches every storage). PostgreSQL only.
   */
  contract: Contract;
  /** `pg.Client`. */
  Client: new (config: Record<string, unknown>) => PgConnection;
  revocations?: Revocations;
  /** The database URL of storage the app created itself; null leaves that tenant out. */
  appManaged?: (placement: Placement) => string | null | undefined;
  /** Further `pg` settings (`ssl` with your CA). Where a client connects, and as whom, cannot be set here. */
  clientConfig?: Record<string, unknown>;
  /** Gets every event read, written or not (for `TenantClients.handleEvent`). It may see an event again. */
  onEvent?: (event: MaturaEvent) => void;
  /** Storages worked on at once (default 8). */
  concurrency?: number;
  /** Each storage's work in a catch-up (default 30 s). */
  timeoutMs?: number;
  /** The whole of one webhook (default 5 s; Matura waits 10). */
  webhookTimeoutMs?: number;
  /** Webhooks leave a storage that failed to the catch-up for this long (default 30 s). */
  retryAfterMs?: number;
  onWarning?: (message: string, err: unknown) => void;
}

export interface SyncReport {
  /** Writes of new events: one event written to three storages counts three times. */
  applied: number;
  /** Tenants whose storage got a full copy. */
  copied: string[];
  /** Tenant to why its storage cannot be written now (not ready, suspended); tried again by the next catch-up. */
  waiting: Record<string, string>;
  /** Tenant to why writing its storage failed; tried again by the next catch-up. */
  failed: Record<string, string>;
  /** Tenants being deleted: delete their data and confirm with `placementDeleted`. */
  retiring: string[];
}

const SERVING = ["provisioned", "migrating", "ready"];
/** Objects whose rows belong to one tenant: an event or snapshot row of these without a tenant is refused. */
const TENANT_ROWS = ["tenant", "workspace", "membership", "grant", "placement"];
const APP_WIDE = ["app_role", "app_manifest"];
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

type Kind = "tenant" | "user" | "app" | "none";
interface Routed { event: MaturaEvent; kind: Kind; who: string }

interface Storage {
  key: string; // where it is; never holds a secret
  shared: boolean;
  schema: string;
  url: string; // app-managed storage
  members: Map<string, string>; // tenant -> placement state
  route?: Route;
  floor: number; // changes at or before this are already here
  safe: number; // every change at or before this is here
  saved: number;
  stopped: boolean; // nothing more is written in this run
  dirty: boolean; // a tenant failed: the place in the feed no longer moves
  blocked: Set<string>;
  lazy: boolean; // found during the run: its place in the feed is left alone
}

interface Run {
  storages: Map<string, Storage>;
  home: Map<string, Storage | null>; // tenant -> its storage, null when it has none that may be written
  report: SyncReport;
  /** Some tenant's storage could not be looked up: it may be any shared one, so none of those moves its place. */
  unlocated: boolean;
}

/** The storage's place in the feed does not move in this run. */
const held = (s: Storage, run: Run): boolean => s.dirty || (s.shared && run.unlocated);

/** The storage cannot be written yet: no credentials to ask for, no contract tables. */
class NotWritable extends Error {}

/** Time one piece of work has; when it is over, its connections are closed and it can write nothing more. */
class Scope {
  over = false;
  private readonly open = new Set<Connection>();

  add(c: Connection): void {
    if (this.over) throw new Error("out of time");
    this.open.add(c);
  }

  end(): void {
    this.over = true;
    for (const c of this.open) c.close();
  }
}

class Connection implements Executor {
  closed = false;

  constructor(readonly client: PgConnection) {
    const lost = (): void => void (this.closed = true);
    client.on("error", lost);
    client.on("end", lost);
  }

  query(sql: string, params?: unknown[]): Promise<QueryResult> {
    if (this.closed) return Promise.reject(new Error("the connection is closed"));
    return this.client.query(sql, params);
  }

  close(): void {
    this.closed = true;
    // pg destroys the socket of a client that is busy, so this does not wait for a server that does not answer
    this.client.end().catch(() => {});
  }
}

const newReport = (): SyncReport => ({ applied: 0, copied: [], waiting: {}, failed: {}, retiring: [] });
const newRun = (): Run => ({ storages: new Map(), home: new Map(), report: newReport(), unlocated: false });

function tidy(r: SyncReport): SyncReport {
  r.copied = [...new Set(r.copied)].sort();
  r.retiring = [...new Set(r.retiring)].sort();
  return r;
}

const why = (err: unknown): string =>
  (err instanceof Error ? `${err.name}: ${err.message}` : String(err)).split("\n")[0]!.slice(0, 300);

function uuidOf(v: unknown): string {
  const s = typeof v === "string" ? v.toLowerCase() : "";
  return UUID.test(s) ? s : "";
}

const objectOf = (v: unknown): Record<string, unknown> =>
  v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : {};

/** A tenant's snapshot holds that tenant's rows and nothing else. */
/**
 * A page of a tenant's snapshot holds that tenant's rows and nothing else. `members` collects the users whose
 * memberships the pages so far held; a user who is not among them is left out (memberships come before users, so this
 * is someone who joined while the pages were read, whom the feed brings).
 */
function checkPage(tenant: string, snap: Snapshot, members: Set<string>): Snapshot {
  const foreign = new RoutingError(`the snapshot of tenant ${tenant} holds another tenant's rows`);
  if (snap.tenant && uuidOf(snap.tenant["id"]) !== tenant) throw foreign;
  const rows = [...(snap.placement ? [snap.placement] : []), ...(snap.workspaces ?? []), ...(snap.memberships ?? []),
    ...(snap.grants ?? [])];
  if (rows.some((row) => uuidOf(row["tenant_id"]) !== tenant)) throw foreign;
  for (const m of snap.memberships ?? []) members.add(uuidOf(m["user_id"]));
  return { ...snap, users: (snap.users ?? []).filter((u) => members.has(uuidOf(u["id"]))) };
}

/**
 * Keeps the contract tables of every tenant's storage current. Make one per process.
 *
 * ```ts
 * const sync = new TenantSync({ api, app: "notes", contract: new Contract("postgresql"), Client: pg.Client });
 * await sync.catchUp(); // at start-up and hourly
 * const receive = webhookHandler({ secret, tenants: sync });
 * ```
 */
export class TenantSync {
  private readonly o: TenantSyncOptions;
  private readonly warn: (message: string, err: unknown) => void;
  private readonly credentials = new Map<string, Route>(); // by storage key
  private readonly shared = new Map<string, Set<string>>(); // shared storage key -> tenants seen in it
  private readonly down = new Map<string, number>(); // storage key -> leave it alone until then (webhooks only)
  private prunedAt: number | undefined; // when the storages' matura_inbox was last pruned
  private active = 0;
  private readonly queue: (() => void)[] = [];

  constructor(options: TenantSyncOptions) {
    this.o = options;
    this.warn = options.onWarning ?? ((message, err) => console.warn(message, err));
  }

  // --- finding the storages ----------------------------------------------------------------------------------------

  private refused(tenant: string, err: unknown, report: SyncReport): void {
    const refusal = err instanceof MaturaAPIError ? classify(tenant, err).refusal : null;
    if (refusal) report.waiting[tenant] = `${refusal.problem}: ${refusal.message}`;
    else report.failed[tenant] = why(err);
  }

  /** The storage of a tenant, added to the run; null when it has none that may be written. */
  private async place(tenant: string, run: Run): Promise<Storage | null> {
    const { report } = run;
    let p: Placement;
    let found: { key: string; shared: boolean; schema: string; url: string };
    try {
      p = await this.o.api.placement(this.o.app, tenant);
      if (uuidOf(p["tenant_id"]) !== tenant) {
        throw new RoutingError(`maturad answered with another tenant's placement when asked for ${tenant}`);
      }
      const state = String(p["state"] ?? "unknown");
      const mode = String(p["mode"] ?? "");
      const managed = p["manager"] === "platform";
      if (state === "deleted") return null;
      if (state === "retiring") {
        report.retiring.push(tenant);
        if (managed && mode !== "shared") return null; // Matura drops this storage; nothing to keep current
      } else if (!SERVING.includes(state)) {
        report.waiting[tenant] = `placement ${state}`;
        return null;
      }
      const schema = mode === "schema" ? String(p["schema_name"] ?? "") : "";
      if (managed) {
        const database = String(p["database_name"] ?? "");
        if (state === "retiring" && !database) return null; // deleted before it had storage: nothing is anywhere
        if (!["shared", "schema", "database"].includes(mode) || !database || (mode === "schema" && !schema)) {
          throw new RoutingError(`tenant ${tenant}'s placement does not say where its storage is`);
        }
        const key = `platform/${String(p["db_server_id"] ?? "")}/${database}/${schema}`;
        found = { key, shared: mode === "shared", schema, url: "" };
      } else {
        const url = this.o.appManaged?.(p);
        if (!url) {
          report.waiting[tenant] = "app-managed storage: no appManaged URL for it";
          return null;
        }
        const u = new URL(url);
        u.password = "";
        const key = "app/" + createHash("sha256").update(`${u.toString()}/${schema}`).digest("hex");
        found = { key, shared: mode === "shared", schema, url };
      }
    } catch (err) {
      this.refused(tenant, err, report);
      run.unlocated = true;
      return null;
    }
    let s = run.storages.get(found.key);
    if (!s) {
      s = { ...found, members: new Map(), floor: 0, safe: 0, saved: 0, stopped: false, dirty: false,
        blocked: new Set(), lazy: false };
      run.storages.set(found.key, s);
    } else if (!(found.shared && s.shared) && !s.members.has(tenant)) {
      // two tenants whose storage should be their own resolve to one: neither is written
      for (const t of [...s.members.keys(), tenant]) {
        report.failed[t] = "two tenants that need storage of their own resolve to the same one";
      }
      s.stopped = true;
    }
    s.members.set(tenant, String(p["state"]));
    if (found.shared) {
      const seen = this.shared.get(found.key) ?? new Set<string>();
      this.shared.set(found.key, seen.add(tenant));
    }
    return s;
  }

  /** The owner credentials of platform-managed storage; `held` uses those already held while they are valid. */
  private async authorise(s: Storage, held = false): Promise<void> {
    if (s.url) return;
    let kept = this.credentials.get(s.key);
    if (kept && kept.expiresAt <= Date.now()) kept = undefined;
    if (held && kept) {
      s.route = kept;
      return;
    }
    // any tenant of shared storage will do: its roles are common to them. A suspended one gets none.
    const tenants = [...s.members].filter(([, state]) => SERVING.includes(state)).map(([t]) => t);
    if (s.shared) tenants.push(...[...(this.shared.get(s.key) ?? [])].filter((t) => !s.members.has(t)));
    let failure: unknown;
    let passing = false;
    for (const tenant of tenants) {
      try {
        const answer = routeOf(tenant, await this.o.api.credentials(this.o.app, tenant, "migrate"));
        // they lead to the storage the placement named: they may have been issued after it moved
        const [, , database, ...schema] = s.key.split("/");
        if (answer.database !== database || (answer.mode === "shared") !== s.shared
          || answer.searchPath !== schema.join("/")) {
          throw new RoutingError(`the credentials of tenant ${tenant} are not for the storage its placement names`);
        }
        this.credentials.set(s.key, answer);
        s.route = answer;
        return;
      } catch (err) {
        failure = err;
        passing = classify(tenant, err).passing;
      }
    }
    if (kept && (s.shared || passing)) {
      s.route = kept; // shared: the roles stay usable while one tenant is suspended
      return;
    }
    throw failure ?? new NotWritable("no tenant of this storage can be asked for its credentials");
  }

  // --- one storage -------------------------------------------------------------------------------------------------

  /** A connection to a storage, with the password asked for again when the server refuses the one held. */
  private async connect(s: Storage, scope: Scope): Promise<Connection> {
    for (let attempt = 0; ; attempt++) {
      try {
        return await this.dial(s, scope);
      } catch (err) {
        const delay = LOGIN_DELAYS_MS[attempt];
        if (s.url || scope.over || !refusedLogin(err) || delay === undefined) throw err;
        await new Promise((resolve) => setTimeout(resolve, delay));
        this.credentials.delete(s.key);
        await this.authorise(s);
      }
    }
  }

  private async dial(s: Storage, scope: Scope): Promise<Connection> {
    const where = s.url
      ? { connectionString: s.url }
      : {
        host: s.route!.host, port: s.route!.port, database: s.route!.database, user: s.route!.user,
        password: s.route!.password,
      };
    const extra: Record<string, unknown> = { ...this.o.clientConfig };
    for (const k of ["connectionString", "host", "port", "database", "user", "password"]) delete extra[k];
    const connection = new Connection(new this.o.Client({
      ...(s.url ? {} : { ssl: sslOf(s.route!.sslmode) }),
      connectionTimeoutMillis: this.o.timeoutMs ?? 30_000,
      application_name: "matura-sync",
      ...extra,
      ...where,
    }));
    scope.add(connection);
    try {
      await connection.client.connect();
    } catch (err) {
      connection.close();
      throw err;
    }
    return connection;
  }

  /**
   * A transaction that is sure to be in the storage meant: the tenant's schema, and for storage that is one tenant's
   * own, no other tenant's rows.
   */
  private async transaction<T>(c: Connection, s: Storage, fn: () => Promise<T>): Promise<T> {
    try {
      await c.query("BEGIN");
      // the tenant's role, and so its plan's limits, may be the one writing
      await c.query("SELECT set_config('idle_in_transaction_session_timeout', '0', true)");
      let table = "matura_sync_cursor";
      if (s.schema) {
        const quoted = `"${s.schema.replaceAll('"', '""')}"`;
        await c.query("SELECT set_config('search_path', $1, true)", [`${quoted}, public`]);
        table = `${quoted}.${table}`;
      }
      const there = await c.query("SELECT to_regclass($1) IS NOT NULL AS found", [table]);
      if (!there.rows?.[0]?.["found"]) {
        throw new NotWritable("the contract tables are not there yet: migrate the storage");
      }
      if (!s.shared) {
        const only = [...s.members.keys()][0]!;
        const other = await c.query("SELECT 1 FROM matura_tenant WHERE id <> $1 LIMIT 1", [only]);
        if (other.rows?.length) {
          throw new RoutingError(`the storage of tenant ${only} holds another tenant's rows: nothing is written`);
        }
      }
      const out = await fn();
      const done = (await c.query("COMMIT")) as QueryResult & { command?: string };
      if (done?.command === "ROLLBACK") throw new Error("the transaction was rolled back: a statement in it failed");
      return out;
    } catch (err) {
      try {
        await c.query("ROLLBACK");
      } catch {
        c.close();
      }
      throw err;
    }
  }

  /** The pages of the tenant's state, each checked to be its own; none when it has turned the app off. */
  private async *snapshotPages(tenant: string): AsyncGenerator<Snapshot> {
    const members = new Set<string>();
    try {
      for await (const page of this.o.api.snapshotPages(this.o.app, tenant)) {
        if (page.app_status === "disabled") return;
        yield checkPage(tenant, page, members);
      }
    } catch (err) {
      if (err instanceof MaturaAPIError && err.status === 404) return;
      throw err;
    }
  }

  /**
   * Write the tenant's full state into the storage, a page per transaction, and note where with the last page;
   * returns the snapshot's place in the feed (its first page's).
   */
  private async copy(c: Connection, s: Storage, tenant: string, report: SyncReport): Promise<number | null> {
    let at: number | null = null;
    for await (const page of this.snapshotPages(tenant)) {
      if (at === null) at = Number(page.cursor);
      await this.transaction(c, s, async () => {
        for (const e of snapshotEvents(page)) await this.o.contract.apply(c, e, { dedupe: false });
        if (!page.next_page) await this.o.contract.saveCursor(c, s.key, `copy:${tenant}`);
      });
    }
    if (at !== null) report.copied.push(tenant);
    return at;
  }

  private async copyIfMissing(c: Connection, s: Storage, tenant: string, report: SyncReport): Promise<void> {
    const done = await this.transaction(c, s, () => this.o.contract.cursor(c, `copy:${tenant}`));
    if (done !== s.key) await this.copy(c, s, tenant, report);
  }

  /**
   * Read the storage's place in the feed and give it the full copies it lacks. A storage that starts afresh (no place,
   * or one that expired) is then repaired with the index ({@link Contract.applyLeft}, {@link Contract.reconcile}):
   * roles deleted and tenants that left or were purged while it was not kept current.
   */
  private async prepare(s: Storage, scope: Scope, report: SyncReport, expired: boolean, index?: SnapshotIndex): Promise<void> {
    await this.authorise(s);
    const c = await this.connect(s, scope);
    try {
      const copies = new Map<string, string | null>();
      const cursor = await this.transaction(c, s, async () => {
        for (const t of s.members.keys()) copies.set(t, await this.o.contract.cursor(c, `copy:${t}`));
        return expired ? null : this.o.contract.cursor(c);
      });
      let first: number | null = null;
      for (const [tenant, state] of s.members) {
        if (!SERVING.includes(state) || (cursor !== null && copies.get(tenant) === s.key)) continue;
        try {
          const at = await this.copy(c, s, tenant, report);
          if (at !== null) first = first === null ? at : Math.min(first, at);
        } catch (err) {
          if (c.closed || scope.over || !s.shared) throw err;
          this.refused(tenant, err, report);
        }
      }
      let from: number;
      if (cursor === null) {
        if (first === null) {
          s.stopped = true; // nothing to start from
          return;
        }
        from = first;
        await this.transaction(c, s, async () => {
          if (index) {
            await this.o.contract.applyLeft(c, this.o.app, index.tenants_left);
            await this.o.contract.reconcile(c, index, listedIn(index));
          }
          await this.o.contract.saveCursor(c, String(from));
        });
      } else {
        from = Number(cursor);
        if (!Number.isSafeInteger(from)) throw new Error(`the stored cursor ${cursor} is not a position of the feed`);
      }
      s.floor = s.safe = s.saved = from;
    } finally {
      c.close();
    }
  }

  private giveUp(s: Storage, err: unknown, report: SyncReport): void {
    s.stopped = true;
    this.down.set(s.key, Date.now() + (this.o.retryAfterMs ?? 30_000));
    this.warn(`matura: cannot write the storage of ${[...s.members.keys()].join(", ")}`, err);
    for (const tenant of s.members.keys()) {
      if (err instanceof NotWritable) report.waiting[tenant] = err.message;
      else this.refused(tenant, err, report);
    }
  }

  /** Run `fn` when a slot is free; false when the deadline passes first. */
  private async slot(fn: () => Promise<void>, deadline?: number): Promise<boolean> {
    if (this.active >= (this.o.concurrency ?? 8)) {
      let timer: NodeJS.Timeout | undefined;
      const got = await new Promise<boolean>((resolve) => {
        const wake = (): void => resolve(true);
        this.queue.push(wake);
        if (deadline !== undefined) {
          timer = setTimeout(() => {
            const i = this.queue.indexOf(wake);
            if (i >= 0) {
              this.queue.splice(i, 1);
              resolve(false);
            }
          }, Math.max(deadline - Date.now(), 0));
        }
      });
      clearTimeout(timer);
      if (!got) return false;
    } else {
      this.active++;
    }
    try {
      await fn();
    } finally {
      const next = this.queue.shift();
      if (next) next(); // the slot passes on
      else this.active--;
    }
    return true;
  }

  /** Work for every storage, a few at once, each within its time. */
  private async each(
    storages: Storage[], report: SyncReport, work: (s: Storage, scope: Scope) => Promise<void>, deadline?: number,
    failed: (s: Storage, err: unknown) => void = (s, err) => this.giveUp(s, err, report),
  ): Promise<void> {
    await Promise.all(storages.map(async (s) => {
      const reached = await this.slot(async () => {
        const scope = new Scope();
        const limit = deadline === undefined ? this.o.timeoutMs ?? 30_000 : Math.max(deadline - Date.now(), 50);
        let timer: NodeJS.Timeout | undefined;
        try {
          await Promise.race([
            work(s, scope),
            new Promise<never>((_, reject) => {
              timer = setTimeout(() => reject(new Error(`the storage did not finish within ${limit} ms`)), limit);
            }),
          ]);
        } catch (err) {
          failed(s, err);
        } finally {
          clearTimeout(timer);
          scope.end();
        }
      }, deadline);
      if (!reached) {
        s.stopped = true;
        for (const t of s.members.keys()) report.waiting[t] = "not reached in time";
      }
    }));
  }

  // --- writing events ----------------------------------------------------------------------------------------------

  /**
   * Where an event belongs. An event that is malformed ({@link InvalidEvent}), or whose tenant is missing or
   * contradicts itself ({@link RoutingError}), is written nowhere.
   */
  private route(event: MaturaEvent): Routed {
    this.o.contract.statements(event);
    const data = objectOf(event.data);
    const obj = typeof data["object"] === "string" ? data["object"] : "";
    const payload = objectOf(obj ? data[obj] : undefined);
    const to = (kind: Kind, who = ""): Routed => ({ event, kind, who });
    if (APP_WIDE.includes(obj)) return to("app");
    if (obj === "user") {
      const id = uuidOf(payload["id"]);
      return id ? to("user", id) : to("none");
    }
    const named = payload[obj === "tenant" ? "id" : "tenant_id"];
    const envelope = (event as Record<string, unknown>)["tenantid"];
    const tenant = uuidOf(named);
    const outer = uuidOf(envelope);
    if ((named && !tenant) || (tenant && outer && tenant !== outer)) {
      throw new RoutingError(`event ${String(event.id)}: its tenant is unreadable or contradicts the envelope's`);
    }
    if (TENANT_ROWS.includes(obj) && !tenant) {
      throw new RoutingError(`event ${String(event.id)}: the ${obj} names no tenant`);
    }
    return tenant || outer ? to("tenant", tenant || outer) : to("none");
  }

  /** One event into one storage, in a transaction of its own, with the app's hooks. */
  private async write(c: Connection, s: Storage, r: Routed, report: SyncReport): Promise<void> {
    const data = objectOf(r.event.data);
    const fresh = await this.transaction(c, s, async () => {
      if (r.kind === "user") {
        // a user's profile goes only where the user already is: never into another tenant's storage
        const here = await c.query("SELECT 1 FROM matura_user WHERE id = $1", [r.who]);
        if (!here.rows?.length) return false;
      }
      const applied = await this.o.contract.apply(c, r.event);
      if (applied && data["object"] === "membership") {
        await this.fillUser(c, r.who, uuidOf(objectOf(data["membership"])["user_id"]));
      }
      return applied;
    });
    if (fresh) report.applied++;
    if (r.event.type === "matura.tenant_app.enabled" && SERVING.includes(s.members.get(r.who) ?? "")) {
      await this.copy(c, s, r.who, report); // it may have been disabled for a while, and was sent nothing meanwhile
    }
  }

  /** A member new to this storage: their profile changed before it had them, so it is read now. */
  private async fillUser(c: Connection, tenant: string, user: string): Promise<void> {
    const row = (await c.query("SELECT version::text AS version FROM matura_user WHERE id = $1", [user])).rows?.[0];
    if (!row || row["version"] !== "0") return;
    for await (const page of this.snapshotPages(tenant)) {
      const users = (page.users ?? []).filter((u) => uuidOf(u["id"]) === user);
      for (const e of snapshotEvents({ cursor: "", users })) await this.o.contract.apply(c, e, { dedupe: false });
      if (users.length) return; // the rest of the snapshot is not needed
    }
  }

  /** Events into one storage, in order. A tenant whose event fails is left out of the rest of the run. */
  private async deliver(c: Connection, s: Storage, events: Routed[], scope: Scope, report: SyncReport): Promise<void> {
    for (const r of events) {
      const group = `${r.kind}:${r.who}`;
      if (s.blocked.has(group)) continue;
      try {
        await this.write(c, s, r, report);
      } catch (err) {
        if (c.closed || scope.over || err instanceof NotWritable || !s.shared || r.kind === "app") throw err;
        s.dirty = true;
        s.blocked.add(group);
        report.failed[r.kind === "tenant" ? r.who : group] = why(err);
        this.warn(`matura: applying event ${String(r.event.id)} failed`, err);
      }
    }
  }

  private seen(event: MaturaEvent): void {
    this.o.revocations?.apply(event as Record<string, unknown>);
    try {
      this.o.onEvent?.(event);
    } catch (err) {
      this.warn(`matura: onEvent failed for event ${String(event.id)}`, err); // it has no say in what is stored
    }
  }

  private async save(c: Connection, s: Storage): Promise<void> {
    await this.transaction(c, s, () => this.o.contract.saveCursor(c, String(s.safe)));
    s.saved = s.safe;
  }

  // --- the change feed ---------------------------------------------------------------------------------------------

  private async placeAll(tenants: string[], run: Run, deadline?: number): Promise<void> {
    await Promise.all(tenants.map(uuidOf).filter(Boolean).map(async (t) => {
      const reached = await this.slot(async () => {
        run.home.set(t, await this.place(t, run));
      }, deadline);
      if (!reached) run.report.waiting[t] = "not reached in time";
    }));
  }

  /**
   * Bring every tenant's storage up to date: full copies where one is lacking, then every change since each storage's
   * place in the feed. Rejects only when maturad cannot be asked for the tenants or the feed; what went wrong with
   * one tenant is in the report.
   */
  async catchUp(maxPages = 1000): Promise<SyncReport> {
    const run = newRun();
    const { report, storages } = run;
    const index = await this.o.api.index(this.o.app);
    await this.placeAll(index.tenants, run);
    const running = (): Storage[] => [...storages.values()].filter((s) => !s.stopped);
    await this.each(running(), report, (s, scope) => this.prepare(s, scope, report, false, index));
    let reading = running();
    if (!reading.length) return tidy(report);
    let position = Math.min(...reading.map((s) => s.floor));
    for (let i = 0; i < maxPages; i++) {
      let page;
      try {
        page = await this.o.api.changes(this.o.app, String(position));
      } catch (err) {
        if (!(err instanceof CursorExpired)) throw err;
        const behind = running().filter((s) => !s.lazy && s.floor <= position);
        await this.each(behind, report, (s, scope) => this.prepare(s, scope, report, true, index));
        reading = running().filter((s) => !s.lazy);
        const lowest = Math.min(...reading.map((s) => s.floor));
        if (!reading.length || lowest <= position) break;
        position = lowest;
        continue;
      }
      const following = Number(page.next_cursor);
      if (!Number.isSafeInteger(following)) throw new Error(`the feed's cursor ${page.next_cursor} is not a position`);
      await this.page(page.items ?? [], following, run);
      position = following;
      if (!page.has_more) break;
    }
    const unsaved = running().filter((s) => !s.lazy && s.safe > s.saved);
    await this.each(unsaved, report, async (s, scope) => this.save(await this.connect(s, scope), s));
    await this.prune(running());
    return tidy(report);
  }

  /**
   * Forget old event ids in each storage, at most once an hour. A storage where that fails is not reported and not left
   * alone: it is tried again next time.
   */
  private async prune(storages: Storage[]): Promise<void> {
    const now = Date.now();
    if (this.prunedAt !== undefined && now - this.prunedAt < PRUNE_EVERY_MS) return;
    this.prunedAt = now;
    await this.each(storages, newRun().report, async (s, scope) => {
      const c = await this.connect(s, scope);
      for (let i = 0; i < PRUNE_BATCHES && !scope.over; i++) {
        if ((await this.transaction(c, s, () => this.o.contract.pruneInbox(c))) < PRUNE_BATCH) break;
      }
    }, undefined, (s, err) => this.warn(`matura: pruning matura_inbox of ${[...s.members.keys()].join(", ")} failed`, err));
  }

  /** Route one page of the feed and write it. */
  private async page(items: MaturaEvent[], following: number, run: Run): Promise<void> {
    const { report, storages } = run;
    const batches = new Map<Storage, Routed[]>();
    for (const event of items) {
      this.seen(event);
      let r: Routed;
      try {
        r = this.route(event);
      } catch (err) {
        if (!(err instanceof RoutingError || err instanceof InvalidEvent)) throw err;
        report.failed[`event:${String(event.id)}`] = err.message;
        this.warn("matura: an event is written nowhere", err);
        continue;
      }
      if (r.kind === "none") continue;
      let targets: Storage[];
      if (r.kind === "tenant") {
        if (!run.home.has(r.who)) await this.found(r.who, run); // enabled during this run, or disabled
        const s = run.home.get(r.who);
        targets = s ? [s] : [];
      } else {
        targets = [...storages.values()];
      }
      const sequence = Number((event as Record<string, unknown>)["sequence"] || following);
      for (const s of targets) {
        if (!s.stopped && sequence > s.floor) batches.set(s, [...(batches.get(s) ?? []), r]);
      }
    }
    for (const s of storages.values()) {
      if (!s.stopped && !batches.has(s) && !held(s, run)) s.safe = Math.max(s.safe, following);
    }
    await this.each([...batches.keys()].filter((s) => !s.stopped), report, async (s, scope) => {
      const c = await this.connect(s, scope);
      await this.deliver(c, s, batches.get(s)!, scope, report);
      if (held(s, run)) return;
      s.safe = Math.max(s.safe, following);
      if (!s.lazy) await this.save(c, s);
    });
  }

  /** Place a tenant the run did not list. */
  private async found(tenant: string, run: Run): Promise<void> {
    const known = new Set(run.storages.keys());
    const s = await this.place(tenant, run);
    run.home.set(tenant, s);
    if (!s || s.stopped) return;
    const isNew = !known.has(s.key);
    s.lazy ||= isNew;
    await this.each([s], run.report, async (_, scope) => {
      if (isNew) await this.authorise(s);
      else if (SERVING.includes(s.members.get(tenant)!)) {
        await this.copyIfMissing(await this.connect(s, scope), s, tenant, run.report);
      }
    });
  }

  // --- one event, from a webhook -----------------------------------------------------------------------------------

  /**
   * Write one event, as a webhook brings it, where it belongs now. A storage that cannot be written within
   * `webhookTimeoutMs` is reported, not thrown: acknowledge the webhook, and the next {@link catchUp} delivers the
   * change, since no storage's place in the feed moves here. Throws {@link InvalidEvent} or {@link RoutingError} for an
   * event that is malformed or whose tenant is missing or contradictory.
   */
  apply(event: MaturaEvent): Promise<SyncReport> {
    // no retries: the webhook has little time, and the next catch-up delivers what it could not
    return withoutRetry(() => this.applyNow(event));
  }

  private async applyNow(event: MaturaEvent): Promise<SyncReport> {
    const r = this.route(event);
    this.seen(event);
    const run = newRun();
    const { report } = run;
    if (r.kind === "none") return report;
    const timeout = this.o.webhookTimeoutMs ?? 5_000;
    const deadline = Date.now() + timeout;
    let timer: NodeJS.Timeout | undefined;
    try {
      await Promise.race([
        r.kind === "tenant"
          ? this.place(r.who, run)
          : this.o.api.index(this.o.app).then((index) => this.placeAll(index.tenants, run, deadline)),
        new Promise<never>((_, reject) => {
          timer = setTimeout(() => reject(new Error("maturad did not answer in time")), timeout);
        }),
      ]);
    } catch (err) {
      report.failed[r.who || "app"] = why(err);
    } finally {
      clearTimeout(timer);
    }
    const due = [...run.storages.values()].filter((s) => {
      if (s.stopped) return false;
      if ((this.down.get(s.key) ?? 0) <= Date.now()) return true;
      for (const t of s.members.keys()) report.waiting[t] = "its storage failed a moment ago";
      return false;
    });
    await this.each(due, report, async (s, scope) => {
      await this.authorise(s, true);
      const c = await this.connect(s, scope);
      await this.deliver(c, s, [r], scope, report);
      const type = event.type;
      if ((type === "matura.placement.provisioned" || type === "matura.placement.ready")
        && SERVING.includes(s.members.get(r.who) ?? "")) {
        await this.copyIfMissing(c, s, r.who, report);
      }
    }, deadline);
    return tidy(report);
  }

  /** Give one tenant's storage a full copy now, for example right after migrating storage the app moved. */
  async refresh(tenantId: string): Promise<SyncReport> {
    const tenant = uuidOf(tenantId);
    if (!tenant) throw new RoutingError(`${JSON.stringify(tenantId.slice(0, 64))} is not a tenant id`);
    const run = newRun();
    const s = await this.place(tenant, run);
    if (s && SERVING.includes(s.members.get(tenant)!)) {
      await this.each([s], run.report, async (_, scope) => {
        await this.authorise(s);
        await this.copy(await this.connect(s, scope), s, tenant, run.report);
      });
    }
    return tidy(run.report);
  }
}
