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
  CursorExpired, MaturaAPIError, PRUNE_BATCHES, PRUNE_EVERY_MS, SNAPSHOT_PAGE, snapshotEvents, type MaturaAPI,
  type Placement, type Snapshot, type SnapshotIndex,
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
  /** Storages worked on at once by catch-ups (default 8), and as many again by webhooks. */
  concurrency?: number;
  /**
   * How many storages a catch-up stays connected to between the pages of the feed (default 32; 0: none). It does not
   * stay connected as a role whose connections the tenant's plan limits.
   */
  connections?: number;
  /** Each step of a catch-up (default 30 s): a page of one tenant's copy, or a storage's part of a feed page. */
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
/** Streams of `matura_sync_cursor` beside `changes`, a storage's place in the feed: where a tenant's copy was made. */
const COPY = "copy:";
/**
 * There while a storage without a place in the feed gets its first copies: the lowest place in the feed of those made so
 * far. The next run goes on from it rather than copying them again.
 */
const COPY_FLOOR = "copy-floor";
const MARKS = `stream IN ('changes', '${COPY_FLOOR}') OR stream LIKE '${COPY}%'`;
/**
 * How long webhooks go by a placement, and by the list of tenants, that maturad answered. An event of the tenant's ends
 * it at once.
 */
const PLACEMENT_AGE_MS = 60_000;
/** How many copies in a row fail for want of maturad before a run leaves the others to the next one. */
const AWAY_AFTER = 3;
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
  conn?: Connection | undefined; // open while it is worked on, and afterwards when kept
  kept: boolean;
}

interface Run {
  slots: Slots;
  fresh: boolean; // placements are asked for, not taken from those held
  /** What the whole run has, for a webhook; without it each step has `timeoutMs`. */
  overall?: Step;
  connections: number; // most storages kept connected
  kept: number;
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

/** Something did not finish in the time it had. */
class OutOfTime extends Error {
  override readonly name = "TimeoutError";
}

/** maturad did not answer while a tenant was copied. */
class Unanswered extends Error {
  constructor(readonly reason: unknown) {
    super(String(reason));
  }
}

/** Time a piece of work has; when it is over, the connections it uses are closed and it can write nothing more. */
class Step {
  over = false;
  private readonly inUse = new Set<Connection>();
  private readonly timer: NodeJS.Timeout;
  private readonly out: Promise<never>;

  constructor(ms: number, what: string) {
    let end!: (err: Error) => void;
    this.out = new Promise<never>((_, reject) => (end = reject));
    this.out.catch(() => {});
    this.timer = setTimeout(() => {
      this.over = true;
      for (const c of this.inUse) void c.close();
      end(new OutOfTime(`${what} did not finish within ${ms} ms`));
    }, ms);
  }

  /** Settles as the work does, or rejects when the time is over. */
  run<T>(fn: (step: Step) => Promise<T>): Promise<T> {
    return Promise.race([fn(this), this.out]);
  }

  /** The work uses the connection while `fn` runs. */
  async using<T>(c: Connection, fn: () => Promise<T>): Promise<T> {
    if (this.over) throw new OutOfTime("out of time");
    this.inUse.add(c);
    try {
      return await fn();
    } finally {
      this.inUse.delete(c);
    }
  }

  done(): void {
    clearTimeout(this.timer);
  }
}

/** So many pieces of work at once. */
class Slots {
  private active = 0;
  private readonly queue: (() => void)[] = [];

  constructor(private readonly most: number) {}

  /** Run `fn` when a slot is free; false when the deadline passes first. */
  async run(fn: () => Promise<void>, deadline?: number): Promise<boolean> {
    if (this.active >= this.most) {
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

  /** Resolves when the server was told, or after a second. */
  async close(): Promise<void> {
    this.closed = true;
    let timer: NodeJS.Timeout | undefined;
    // pg destroys the socket of a client that is busy, so this does not wait for a server that does not answer
    await Promise.race([this.client.end().catch(() => {}), new Promise((resolve) => {
      timer = setTimeout(resolve, 1_000);
    })]);
    clearTimeout(timer);
  }
}

const newReport = (): SyncReport => ({ applied: 0, copied: [], waiting: {}, failed: {}, retiring: [] });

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

/** A place in the feed, as maturad and `matura_sync_cursor` write it. */
function positionOf(cursor: unknown): number {
  const at = cursor === null || cursor === undefined || cursor === "" ? NaN : Number(cursor);
  if (!Number.isSafeInteger(at)) throw new Error(`the cursor ${String(cursor)} is not a position of the feed`);
  return at;
}

/** Where app-managed storage is, as every Matura SDK writes it: they may share one `matura_sync_cursor`. */
function whereOf(url: string): string {
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    throw new RoutingError("the appManaged URL cannot be read");
  }
  const host = decodeURIComponent(u.searchParams.get("host") ?? u.hostname).replace(/^\[(.*)\]$/, "$1");
  const port = u.port || u.searchParams.get("port") || "5432";
  return `${host}:${port}/${decodeURIComponent(u.pathname.slice(1))}/${decodeURIComponent(u.username)}`;
}

const objectOf = (v: unknown): Record<string, unknown> =>
  v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : {};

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
  private readonly slots: Slots; // catch-ups' and refresh's
  private readonly webhooks: Slots; // webhooks' own: a long catch-up does not hold them up
  private readonly placements = new Map<string, { placement: Placement; until: number }>();
  private readonly changes = new Map<string, number>(); // tenant -> how often its placement was forgotten
  private tenants: string[] = []; // the tenants that have the app
  private tenantsUntil = 0; // when they are asked for again
  private relisted = 0; // how often they were forgotten

  constructor(options: TenantSyncOptions) {
    this.o = options;
    this.slots = new Slots(options.concurrency ?? 8);
    this.webhooks = new Slots(options.concurrency ?? 8);
    this.warn = options.onWarning ?? ((message, err) => console.warn(message, err));
  }

  // --- finding the storages ----------------------------------------------------------------------------------------

  private newRun(overall?: Step): Run {
    return {
      slots: overall ? this.webhooks : this.slots, fresh: !overall, ...(overall ? { overall } : {}),
      connections: overall ? 0 : this.o.connections ?? 32, kept: 0, storages: new Map(), home: new Map(),
      report: newReport(), unlocated: false,
    };
  }

  /** One step of the run, at most as long as a step may take. */
  private async within<T>(run: Run, fn: (step: Step) => Promise<T>): Promise<T> {
    if (run.overall) return run.overall.run(fn);
    const step = new Step(this.o.timeoutMs ?? 30_000, "a step");
    try {
      return await step.run(fn);
    } finally {
      step.done();
    }
  }

  /** The tenant's placement; one held serves a webhook. */
  private async placement(tenant: string, run: Run): Promise<Placement> {
    const kept = this.placements.get(tenant);
    if (!run.fresh && kept && Date.now() < kept.until) return kept.placement;
    const changes = this.changes.get(tenant);
    const placement = await this.o.api.placement(this.o.app, tenant);
    if (uuidOf(placement["tenant_id"]) !== tenant) {
      throw new RoutingError(`maturad answered with another tenant's placement when asked for ${tenant}`);
    }
    if (this.changes.get(tenant) === changes) {
      this.placements.set(tenant, { placement, until: Date.now() + PLACEMENT_AGE_MS });
    }
    return placement;
  }

  /** Drop the placement held of a tenant. */
  private forget(tenant: string): void {
    this.placements.delete(tenant);
    this.changes.set(tenant, (this.changes.get(tenant) ?? 0) + 1);
  }

  /** Drop what an event makes out of date: the tenant's placement, and the list of tenants. */
  private changed(r: Routed): void {
    const object = objectOf(r.event.data)["object"];
    if (r.kind !== "tenant" || (object !== "tenant" && object !== "placement" && object !== "tenant_app")) return;
    this.forget(r.who);
    if (object !== "placement") {
      this.tenantsUntil = 0;
      this.relisted++;
    }
  }

  /** Read the index and hold its tenants for webhooks. */
  private async index(): Promise<SnapshotIndex> {
    const relisted = this.relisted;
    const index = await this.o.api.index(this.o.app);
    if (this.relisted === relisted) {
      this.tenants = index.tenants;
      this.tenantsUntil = Date.now() + PLACEMENT_AGE_MS;
    }
    return index;
  }

  /** The tenants that have the app, for a webhook. */
  private async everyone(): Promise<string[]> {
    return Date.now() < this.tenantsUntil ? this.tenants : (await this.index()).tenants;
  }

  private refused(tenant: string, failure: unknown, report: SyncReport): void {
    const err = failure instanceof Unanswered ? failure.reason : failure;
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
      p = await this.placement(tenant, run);
      const state = String(p["state"] ?? "unknown");
      const mode = String(p["mode"] ?? "");
      const managed = p["manager"] === "platform";
      if (state === "deleted") {
        // shared storage is still there for the others, and gets the tenant's last events (matura.tenant.deleted)
        if (mode !== "shared" || (managed && !p["database_name"])) return null;
      } else if (state === "retiring") {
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
        let url: string | null | undefined;
        try {
          url = this.o.appManaged?.(p);
        } catch (err) {
          if (state !== "deleted") throw err;
        }
        if (!url) {
          if (state !== "deleted") report.waiting[tenant] = "app-managed storage: no appManaged URL for it";
          return null;
        }
        const key = "app/" + createHash("sha256").update(`${whereOf(url)}/${schema}`).digest("hex");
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
        blocked: new Set(), lazy: false, kept: false };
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
      if (p["state"] === "deleted") seen.delete(tenant); // it gives no credentials any more
      else seen.add(tenant);
      this.shared.set(found.key, seen);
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
    const tenants = [...s.members].filter(([, state]) => SERVING.includes(state)).map(([t]) => t).sort();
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

  /** The storage's connection: the one kept, or a new one, which the run closes or keeps ({@link rest}). */
  private async open(s: Storage, step: Step): Promise<Connection> {
    const kept = s.conn;
    if (kept) {
      try {
        await step.using(kept, () => kept.query("SELECT 1"));
        return kept;
      } catch (err) {
        await kept.close();
        if (step.over) throw err;
      }
    }
    return (s.conn = await this.connect(s, step));
  }

  /** Close the storage's connection, or keep it for the next page of the feed. */
  private async rest(s: Storage, run: Run): Promise<void> {
    const c = s.conn;
    if (!c) return;
    const limited = (s.route?.connectionLimit ?? 0) > 0; // the app needs the few there are
    if (!s.kept && !limited && run.kept < run.connections) {
      s.kept = true;
      run.kept++;
    }
    if (s.kept && !s.stopped && !c.closed) return;
    if (s.kept) {
      s.kept = false;
      run.kept--;
    }
    s.conn = undefined;
    await c.close();
  }

  /** A connection to a storage, with the password asked for again when the server refuses the one held. */
  private async connect(s: Storage, step: Step): Promise<Connection> {
    for (let attempt = 0; ; attempt++) {
      try {
        return await this.dial(s, step);
      } catch (err) {
        const delay = LOGIN_DELAYS_MS[attempt];
        if (s.url || step.over || !refusedLogin(err) || delay === undefined) throw err;
        await new Promise((resolve) => setTimeout(resolve, delay));
        this.credentials.delete(s.key);
        await this.authorise(s);
      }
    }
  }

  private async dial(s: Storage, step: Step): Promise<Connection> {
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
    try {
      await step.using(connection, () => connection.client.connect());
      if (step.over) throw new OutOfTime("out of time"); // nobody waits for it any more
    } catch (err) {
      void connection.close();
      throw err;
    }
    return connection;
  }

  /**
   * A transaction that is sure to be in the storage meant: the tenant's schema, and for storage that is one tenant's
   * own, no other tenant's rows.
   */
  private transaction<T>(step: Step, c: Connection, s: Storage, fn: () => Promise<T>): Promise<T> {
    return step.using(c, () => this.transact(c, s, fn));
  }

  private async transact<T>(c: Connection, s: Storage, fn: () => Promise<T>): Promise<T> {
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
        void c.close();
      }
      throw err;
    }
  }

  /** A page of the tenant's state, checked to be its own; null when it does not have the app. */
  private async snapshotPage(tenant: string, page: string, members: Set<string>): Promise<Snapshot | null> {
    let snap: Snapshot;
    try {
      snap = await this.o.api.snapshot(this.o.app, tenant, { limit: SNAPSHOT_PAGE, ...(page ? { page } : {}) });
    } catch (err) {
      if (err instanceof MaturaAPIError && err.status === 404) return null;
      throw classify(tenant, err).passing ? new Unanswered(err) : err;
    }
    return snap.app_status === "disabled" ? null : checkPage(tenant, snap, members);
  }

  /**
   * Write the tenant's full state into the storage, each page read and written as a step of its own, and note where with
   * the last page. When the storage starts afresh, `first` holds the lowest place in the feed of the copies it has
   * (null: none), which that page stores too. A tenant that does not have the app gives nothing and no error.
   */
  private async copy(s: Storage, tenant: string, run: Run, first?: { at: number | null }): Promise<void> {
    const members = new Set<string>();
    let at: number | null = null;
    let page = "";
    for (;;) {
      const from = page;
      const read = await this.within(run, async (step) => {
        const snap = await this.snapshotPage(tenant, from, members);
        if (!snap) return null;
        const place = at ?? positionOf(snap.cursor);
        const following = snap.next_page ?? "";
        if (following && following === from) throw new Error("the snapshot does not move on");
        const c = s.conn!;
        await this.transaction(step, c, s, async () => {
          for (const e of snapshotEvents(snap)) await this.o.contract.apply(c, e, { dedupe: false });
          if (following) return;
          if (first && (first.at === null || place < first.at)) {
            await this.o.contract.saveCursor(c, String(place), COPY_FLOOR);
          }
          await this.o.contract.saveCursor(c, s.key, COPY + tenant);
        });
        return { place, following };
      });
      if (!read) return;
      at = read.place;
      page = read.following;
      if (!page) break;
    }
    if (first && (first.at === null || at < first.at)) first.at = at;
    run.report.copied.push(tenant);
  }

  private async copyIfMissing(s: Storage, tenant: string, run: Run): Promise<void> {
    const c = s.conn!;
    const made = await this.within(run, (step) =>
      this.transaction(step, c, s, () => this.o.contract.cursor(c, COPY + tenant)));
    if (made !== s.key) await this.copy(s, tenant, run);
  }

  /**
   * The storage's place in the feed, the lowest place of its first copies while it has none, and where each tenant's copy
   * was made. A storage that starts afresh, for want of both or because its place expired, forgets all of them.
   */
  private places(
    step: Step, s: Storage, expired: boolean,
  ): Promise<{ cursor: string | null; floor: string | null; copies: Map<string, string> }> {
    const c = s.conn!;
    return this.transaction(step, c, s, async () => {
      const marks = new Map<string, string>();
      for (const row of (await c.query(`SELECT stream, cursor FROM matura_sync_cursor WHERE ${MARKS}`)).rows ?? []) {
        marks.set(String(row["stream"]), String(row["cursor"]));
      }
      const cursor = marks.get("changes") || null;
      const floor = marks.get(COPY_FLOOR) || null;
      if (expired || (cursor === null && floor === null)) {
        await c.query(`DELETE FROM matura_sync_cursor WHERE ${MARKS}`);
        return { cursor: null, floor: null, copies: new Map() };
      }
      const copies = new Map<string, string>();
      for (const [stream, at] of marks) if (stream.startsWith(COPY)) copies.set(stream.slice(COPY.length), at);
      return { cursor, floor, copies };
    });
  }

  /**
   * Read the storage's place in the feed and give it the full copies it lacks. A storage that starts afresh (no place,
   * or one that expired) is then repaired with the index ({@link Contract.applyLeft}, {@link Contract.reconcile}):
   * roles deleted and tenants that left or were purged while it was not kept current. Copies made by a run that did not
   * come to the end of that are not made again.
   */
  private async prepare(s: Storage, expired: boolean, index: SnapshotIndex, run: Run): Promise<void> {
    const { report } = run;
    const { cursor, floor, copies } = await this.within(run, async (step) => {
      await this.authorise(s);
      await this.open(s, step);
      return this.places(step, s, expired);
    });
    const c = s.conn!;
    const known = cursor ?? floor;
    const first = { at: known === null ? null : positionOf(known) };
    let away = 0;
    for (const [tenant, state] of [...s.members].sort(([a], [b]) => (a < b ? -1 : 1))) {
      if (!SERVING.includes(state) || copies.get(tenant) === s.key) continue;
      if (away >= AWAY_AFTER) {
        report.failed[tenant] = "not copied: maturad does not answer";
        continue;
      }
      try {
        await this.copy(s, tenant, run, cursor === null ? first : undefined);
        away = 0;
      } catch (err) {
        if (c.closed || !s.shared) throw err;
        away = err instanceof Unanswered || err instanceof OutOfTime ? away + 1 : 0;
        this.refused(tenant, err, report);
      }
    }
    const from = first.at;
    if (from === null) {
      s.stopped = true; // nothing to start from
      return;
    }
    if (cursor === null) {
      await this.within(run, (step) => this.transaction(step, c, s, async () => {
        await this.o.contract.applyLeft(c, this.o.app, index.tenants_left);
        await this.o.contract.reconcile(c, index, listedIn(index));
        await c.query("DELETE FROM matura_sync_cursor WHERE stream = $1", [COPY_FLOOR]);
        await this.o.contract.saveCursor(c, String(from));
      }));
    }
    s.floor = s.safe = s.saved = from;
  }

  private giveUp(s: Storage, err: unknown, report: SyncReport): void {
    s.stopped = true;
    this.down.set(s.key, Date.now() + (this.o.retryAfterMs ?? 30_000));
    this.warn(`matura: cannot write the storage of ${[...s.members.keys()].join(", ")}`, err);
    for (const [tenant, state] of s.members) {
      this.forget(tenant); // its storage may have moved
      // the last tenant of its storage: nobody can be asked for its credentials
      if (state === "deleted" && err instanceof NotWritable) continue;
      if (err instanceof NotWritable) report.waiting[tenant] = err.message;
      else this.refused(tenant, err, report);
    }
  }

  /**
   * Work for every storage, as many at once as the run has slots. What work takes is bounded by its steps ({@link within}).
   * A connection it opened is then closed or kept.
   */
  private async each(
    storages: Storage[], run: Run, work: (s: Storage) => Promise<void>, deadline?: number,
  ): Promise<void> {
    await Promise.all(storages.map(async (s) => {
      let reached = false;
      await run.slots.run(async () => {
        if (run.overall?.over) return;
        reached = true;
        try {
          await work(s);
        } catch (err) {
          this.giveUp(s, err, run.report);
        }
        await this.rest(s, run);
      }, deadline);
      if (reached) return;
      s.stopped = true; // out of time: the storage is not at fault
      for (const t of s.members.keys()) run.report.waiting[t] = "not reached in time";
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
  private async write(step: Step, c: Connection, s: Storage, r: Routed, report: SyncReport): Promise<void> {
    const fresh = await this.transaction(step, c, s, async () => {
      if (r.kind === "user") {
        // a user's profile goes only where the user already is: never into another tenant's storage
        const here = await c.query("SELECT 1 FROM matura_user WHERE id = $1", [r.who]);
        if (!here.rows?.length) return false;
      }
      return this.o.contract.apply(c, r.event);
    });
    if (fresh) report.applied++;
  }

  /**
   * Events into one storage, in order, and then what they leave to do ({@link finish}). A tenant whose event fails is left
   * out of the rest of the run.
   */
  private async deliver(s: Storage, events: Routed[], run: Run): Promise<void> {
    const { report } = run;
    const copies = new Set<string>(); // tenants that enabled the app: they need a full copy
    const joined = new Map<string, Set<string>>(); // tenant -> users its memberships name
    await this.within(run, async (step) => {
      const c = await this.open(s, step);
      for (const r of events) {
        const group = `${r.kind}:${r.who}`;
        if (s.blocked.has(group)) continue;
        try {
          await this.write(step, c, s, r, report);
        } catch (err) {
          if (c.closed || step.over || err instanceof NotWritable || !s.shared || r.kind === "app") throw err;
          s.dirty = true;
          s.blocked.add(group);
          report.failed[r.kind === "tenant" ? r.who : group] = why(err);
          this.warn(`matura: applying event ${String(r.event.id)} failed`, err);
          continue;
        }
        const data = objectOf(r.event.data);
        if (r.event.type === "matura.tenant_app.enabled" && SERVING.includes(s.members.get(r.who) ?? "")) {
          copies.add(r.who); // it may have been disabled for a while, and was sent nothing meanwhile
        } else if (data["object"] === "membership") {
          const user = uuidOf(objectOf(data["membership"])["user_id"]);
          if (user) joined.set(r.who, (joined.get(r.who) ?? new Set<string>()).add(user));
        }
      }
    });
    await this.finish(s, copies, joined, run);
  }

  /**
   * Do what a batch of events left to do. What fails for one tenant of shared storage leaves the others alone, and the
   * storage's place in the feed where it is, so the events that led to it come again.
   */
  private async finish(s: Storage, copies: Set<string>, joined: Map<string, Set<string>>, run: Run): Promise<void> {
    const c = s.conn!;
    const attempt = async (tenant: string, fn: () => Promise<void>): Promise<void> => {
      try {
        await fn();
      } catch (err) {
        if (c.closed || run.overall?.over || !s.shared) throw err;
        s.dirty = true;
        s.blocked.add(`tenant:${tenant}`);
        this.refused(tenant, err, run.report);
        this.warn(`matura: completing the data of tenant ${tenant} failed`, err);
      }
    };
    for (const tenant of copies) {
      joined.delete(tenant);
      await attempt(tenant, () => this.copy(s, tenant, run));
    }
    if (!joined.size) return;
    // a member new to this storage had their profile changed before it had them, so it is read now
    const named = [...new Set([...joined.values()].flatMap((users) => [...users]))];
    const unknown = await this.within(run, (step) => this.transaction(step, c, s, async () => new Set(
      ((await c.query("SELECT id::text AS id FROM matura_user WHERE id = ANY($1::uuid[]) AND version = 0", [named])).rows ?? [])
        .map((row) => String(row["id"])))));
    for (const tenant of [...joined.keys()].sort()) {
      const users = [...joined.get(tenant)!].filter((u) => unknown.has(u));
      if (!users.length) continue;
      await attempt(tenant, () => this.within(run, async (step) => {
        let rows: Record<string, unknown>[];
        try {
          rows = await this.o.api.snapshotUsers(this.o.app, tenant, users);
        } catch (err) {
          if (err instanceof MaturaAPIError && err.status === 404) return;
          throw err;
        }
        if (!rows.length) return;
        await this.transaction(step, c, s, async () => {
          for (const e of snapshotEvents({ cursor: "", users: rows })) await this.o.contract.apply(c, e, { dedupe: false });
        });
      }));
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

  private async save(s: Storage, run: Run): Promise<void> {
    await this.within(run, async (step) => {
      const c = await this.open(s, step);
      await this.transaction(step, c, s, () => this.o.contract.saveCursor(c, String(s.safe)));
    });
    s.saved = s.safe;
  }

  // --- the change feed ---------------------------------------------------------------------------------------------

  private async placeAll(tenants: string[], run: Run, deadline?: number): Promise<void> {
    await Promise.all(tenants.map(uuidOf).filter(Boolean).map(async (t) => {
      const reached = await run.slots.run(async () => {
        run.home.set(t, await this.place(t, run));
      }, deadline);
      if (!reached) run.report.waiting[t] = "not reached in time";
    }));
  }

  /**
   * Bring every tenant's storage up to date: full copies where one is lacking, then every change since each storage's
   * place in the feed. Rejects only when maturad cannot be asked for the tenants or the feed; what went wrong with
   * one tenant is in the report. A run that ends early, in a first copy too, is continued by the next.
   */
  async catchUp(maxPages = 1000): Promise<SyncReport> {
    const run = this.newRun();
    try {
      return await this.follow(run, maxPages);
    } finally {
      await Promise.all([...run.storages.values()].map((s) => s.conn?.close()));
    }
  }

  private async follow(run: Run, maxPages: number): Promise<SyncReport> {
    const { report, storages } = run;
    const index = await this.index();
    await this.placeAll(index.tenants, run);
    const running = (): Storage[] => [...storages.values()].filter((s) => !s.stopped);
    await this.each(running(), run, (s) => this.prepare(s, false, index, run));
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
        await this.each(behind, run, (s) => this.prepare(s, true, index, run));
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
    await this.each(unsaved, run, (s) => this.save(s, run));
    await this.prune(running(), run);
    return tidy(report);
  }

  /**
   * Forget old event ids in each storage, at most once an hour. A storage where that fails is not reported and not left
   * alone: it is tried again next time.
   */
  private async prune(storages: Storage[], run: Run): Promise<void> {
    const now = Date.now();
    if (this.prunedAt !== undefined && now - this.prunedAt < PRUNE_EVERY_MS) return;
    this.prunedAt = now;
    await this.each(storages, run, async (s) => {
      try {
        await this.within(run, async (step) => {
          const c = await this.open(s, step);
          for (let i = 0; i < PRUNE_BATCHES && !step.over; i++) {
            if ((await this.transaction(step, c, s, () => this.o.contract.pruneInbox(c))) < PRUNE_BATCH) break;
          }
        });
      } catch (err) {
        this.warn(`matura: pruning matura_inbox of ${[...s.members.keys()].join(", ")} failed`, err);
      }
    });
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
      this.changed(r);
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
    await this.each([...batches.keys()].filter((s) => !s.stopped), run, async (s) => {
      await this.deliver(s, batches.get(s)!, run);
      if (held(s, run)) return;
      s.safe = Math.max(s.safe, following);
      if (!s.lazy) await this.save(s, run);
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
    await this.each([s], run, async () => {
      if (isNew) {
        await this.within(run, () => this.authorise(s));
      } else if (SERVING.includes(s.members.get(tenant)!)) {
        await this.within(run, (step) => this.open(s, step));
        await this.copyIfMissing(s, tenant, run);
      }
    });
  }

  // --- one event, from a webhook -----------------------------------------------------------------------------------

  /**
   * Write one event, as a webhook brings it, where it belongs now. A storage that cannot be written within
   * `webhookTimeoutMs` is reported, not thrown: acknowledge the webhook, and the next {@link catchUp} delivers the
   * change, since no storage's place in the feed moves here. Placements, and the list of tenants, are asked for at most
   * once a minute, and again after an event that may change them. Throws {@link InvalidEvent} or {@link RoutingError} for
   * an event that is malformed or whose tenant is missing or contradictory.
   */
  apply(event: MaturaEvent): Promise<SyncReport> {
    // no retries: the webhook has little time, and the next catch-up delivers what it could not
    return withoutRetry(() => this.applyNow(event));
  }

  private async applyNow(event: MaturaEvent): Promise<SyncReport> {
    const r = this.route(event);
    this.changed(r);
    this.seen(event);
    if (r.kind === "none") return newReport();
    const timeout = this.o.webhookTimeoutMs ?? 5_000;
    const deadline = Date.now() + timeout;
    const overall = new Step(timeout, "the webhook");
    try {
      return await this.deliverNow(r, this.newRun(overall), overall, deadline);
    } finally {
      overall.done();
    }
  }

  private async deliverNow(r: Routed, run: Run, overall: Step, deadline: number): Promise<SyncReport> {
    const { report } = run;
    try {
      await overall.run(async () => {
        if (r.kind === "tenant") await this.place(r.who, run);
        else await this.placeAll(await this.everyone(), run, deadline);
      });
    } catch (err) {
      report.failed[r.who || "app"] = why(err);
    }
    const due = [...run.storages.values()].filter((s) => {
      if (s.stopped) return false;
      if ((this.down.get(s.key) ?? 0) <= Date.now()) return true;
      for (const t of s.members.keys()) report.waiting[t] = "its storage failed a moment ago";
      return false;
    });
    await this.each(due, run, async (s) => {
      await this.within(run, () => this.authorise(s, true));
      await this.deliver(s, [r], run);
      const type = r.event.type;
      if ((type === "matura.placement.provisioned" || type === "matura.placement.ready")
        && SERVING.includes(s.members.get(r.who) ?? "")) {
        await this.copyIfMissing(s, r.who, run);
      }
    }, deadline);
    return tidy(report);
  }

  /** Give one tenant's storage a full copy now, for example right after migrating storage the app moved. */
  async refresh(tenantId: string): Promise<SyncReport> {
    const tenant = uuidOf(tenantId);
    if (!tenant) throw new RoutingError(`${JSON.stringify(tenantId.slice(0, 64))} is not a tenant id`);
    const run = this.newRun();
    run.connections = 0;
    const s = await this.place(tenant, run);
    if (s && SERVING.includes(s.members.get(tenant)!)) {
      await this.each([s], run, async () => {
        await this.within(run, async (step) => {
          await this.authorise(s);
          await this.open(s, step);
        });
        await this.copy(s, tenant, run);
      });
    }
    return tidy(run.report);
  }
}
