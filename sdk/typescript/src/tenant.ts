// SPDX-License-Identifier: Apache-2.0
/**
 * Database transactions routed and scoped to a tenant (technical specification §7.5), for `pg` and platform-managed
 * placements in all three modes: one pool for all shared tenants, one small pool for each schema or database tenant.
 * What was fetched for a tenant is only ever used for that tenant. The SDK does not depend on `pg`: give it `pg.Pool`.
 */

import { createHash } from "node:crypto";

import type { MaturaEvent } from "./contract.js";
import { MaturaAPIError, PROBLEM_TYPE_PREFIX, problemName, withoutRetry } from "./errors.js";
import type { Credentials, Placement } from "./feed.js";
import { HeldCache } from "./held.js";
import type { Principal } from "./principal.js";
import { checkRoleOnce } from "./runtime-role.js";

/** The tenant cannot be served now; `status` and `problem` say how to answer the request. */
export class TenantError extends Error {
  readonly status: number = 503;
  readonly problem: string = "tenant-not-ready";
  /** Seconds to wait before trying again, when waiting helps. */
  readonly retryAfter: number | undefined;

  constructor(readonly tenantId: string | null, message: string, options?: { cause?: unknown }) {
    super(message, options);
    this.name = new.target.name;
  }
}

/** A tenant transaction was asked for without a tenant. */
export class NoTenant extends TenantError {
  override readonly status = 403;
  override readonly problem = "no-tenant";
  constructor(message = "no tenant: choose an organisation first") {
    super(null, message);
  }
}

/** The tenant's placement is not `ready` for the app: answer 503 with `Retry-After`. */
export class TenantNotReady extends TenantError {
  override readonly retryAfter = 5;
  constructor(tenantId: string, message: string, readonly state: string | null = null, options?: { cause?: unknown }) {
    super(tenantId, message, options);
  }
}

/** The tenant is suspended: Matura hands out no credentials for it. */
export class TenantSuspended extends TenantError {
  override readonly status = 403;
  override readonly problem = "tenant-suspended";
}

/** The SDK cannot route the tenant's data: the app manages it itself, or maturad's answer makes no sense. */
export class RoutingError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "RoutingError";
  }
}

/** The answer for a refused tenant (problem+json), or null for any other error. */
export function tenantProblem(err: unknown): { status: number; headers: Record<string, string>; body: string } | null {
  if (!(err instanceof TenantError)) return null;
  const headers: Record<string, string> = { "content-type": "application/problem+json" };
  if (err.retryAfter !== undefined) headers["retry-after"] = String(err.retryAfter);
  const body = { type: PROBLEM_TYPE_PREFIX + err.problem, status: err.status, detail: err.message };
  return { status: err.status, headers, body: JSON.stringify(body) };
}

/** What the router needs of {@link MaturaAPI}. */
export interface PlacementSource {
  placement(app: string, tenantId: string): Promise<Placement>;
  credentials(app: string, tenantId: string, purpose?: "runtime" | "migrate"): Promise<Credentials>;
}

/** The part of a `pg` client the router uses. */
export interface PgClient {
  query(...args: any[]): any;
  release(destroy?: boolean): void;
  on(event: "error", listener: (err: Error) => void): unknown;
  removeListener(event: "error", listener: (err: Error) => void): unknown;
}

/** The part of a `pg` pool the router uses. */
export interface PgPool {
  connect(): Promise<PgClient>;
  end(): Promise<void>;
  on(event: "error", listener: (err: Error) => void): unknown;
}

export interface QueryResult<R = Record<string, unknown>> {
  rows: R[];
  rowCount: number | null;
}

/** The transaction `fn` gets. It refuses every query once the transaction has ended. */
export interface TenantDb {
  query<R = Record<string, unknown>>(
    text: string | { text: string; values?: unknown[]; name?: string; rowMode?: "array" },
    values?: unknown[],
  ): Promise<QueryResult<R>>;
}

export interface TenantClientsOptions {
  /** A {@link MaturaAPI}. */
  api: PlacementSource;
  /** The app's slug. */
  app: string;
  /** `pg.Pool`. */
  Pool: new (config: Record<string, unknown>) => PgPool;
  /** Pools kept, least recently used closed first and never one in use (default 200). */
  maxPools?: number;
  /**
   * An unused pool, and an idle connection, is closed after this (default 60 s for a schema or database tenant's, 10
   * minutes for the pool all shared tenants use).
   */
  idleMs?: number;
  /**
   * Connections of a schema or database tenant's pool (default 5). When the tenant's plan limits its role's connections,
   * the pool has at most that limit divided by `replicas`, and at least 1.
   */
  max?: number;
  /** How many processes of the app serve the same tenants (default 1). */
  replicas?: number;
  /** Connections of the pool all shared tenants use (default 10). */
  sharedMax?: number;
  /**
   * How long a transaction waits for a connection (default 5 s, or `poolConfig.connectionTimeoutMillis` if shorter); then
   * the tenant is not ready.
   */
  acquireTimeoutMs?: number;
  /**
   * How long credentials are used without maturad confirming them (default 60 s, or until `expires_at` if sooner). They
   * are asked for again beside the callers from three quarters of it on.
   */
  maxAgeMs?: number;
  /**
   * Further `pg` pool settings (timeouts, `ssl` with your CA). Where a pool connects, and as whom, cannot be set here.
   */
  poolConfig?: Record<string, unknown>;
  /** Leaves out the check that row-level security binds the role shared tenants use ({@link checkRuntimeRole}). */
  allowOwnerRole?: boolean;
  /**
   * Refreshes that failed while credentials held are still used, pool errors, and a role of shared tenants that row-level
   * security does not bind (default `console.warn`).
   */
  onWarning?: (message: string, err: unknown) => void;
  /** Milliseconds since the epoch, for tests. */
  now?: () => number;
}

export interface Route {
  host: string;
  port: number;
  sslmode: string;
  database: string;
  user: string;
  password: string;
  mode: "shared" | "schema" | "database";
  searchPath: string;
  expiresAt: number;
  /** The most connections the role may have; 0 without a limit. */
  connectionLimit: number;
}

interface PoolState {
  pool: PgPool;
  shared: boolean;
  leases: number;
  usedAt: number;
  retired: boolean;
}

/**
 * DISCARD ALL without DEALLOCATE ALL, which would pull named prepared statements from under `pg`. Run before a
 * connection of the shared pool is used again: temporary tables, held cursors, session settings and the like of one
 * tenant must not be there for the next.
 */
const RESET = "RESET SESSION AUTHORIZATION; RESET ALL; CLOSE ALL; UNLISTEN *; SELECT pg_advisory_unlock_all(); "
  + "DISCARD TEMP; DISCARD SEQUENCES; DISCARD PLANS";

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
/** The waits before each further attempt to log in; the first retry is at once. */
export const LOGIN_DELAYS_MS = [0, 200, 1_000];

/** The server turned the login away (invalid_password, invalid_authorization_specification). */
export function refusedLogin(err: unknown): boolean {
  const code = (err as { code?: unknown } | null)?.code;
  return code === "28P01" || code === "28000";
}

/** The server takes no more connections, of this role or at all (too_many_connections, configuration_limit_exceeded). */
function full(err: unknown): boolean {
  const code = (err as { code?: unknown } | null)?.code;
  return code === "53300" || code === "53400";
}

export function tenantIdOf(who: Principal | string | null | undefined): string {
  const raw = typeof who === "string" ? who : who?.tenantId;
  if (!raw) throw new NoTenant();
  const id = raw.toLowerCase();
  if (!UUID.test(id)) throw new NoTenant(`${JSON.stringify(raw.slice(0, 64))} is not a tenant id`);
  return id;
}

export function routeOf(tenant: string, c: Credentials): Route {
  const text = (k: string): string => (typeof c[k] === "string" ? (c[k] as string) : "");
  const port = Number(c["port"]);
  const mode = text("mode");
  // an empty field would make pg fall back to the process's own PG* settings: refuse instead
  if (!text("host") || !Number.isInteger(port) || port <= 0 || !text("database") || !text("user") || !text("password")) {
    throw new RoutingError(`the credentials for tenant ${tenant} are incomplete`);
  }
  if (mode !== "shared" && mode !== "database" && !(mode === "schema" && text("search_path"))) {
    throw new RoutingError(`the credentials for tenant ${tenant} have mode ${JSON.stringify(mode)} and no usable schema`);
  }
  const expiresAt = Date.parse(text("expires_at"));
  const limit = Number(c["connection_limit"] ?? 0);
  return {
    host: text("host"), port, sslmode: text("sslmode") || "require", database: text("database"), user: text("user"),
    password: text("password"), mode, searchPath: text("search_path"), expiresAt: Number.isNaN(expiresAt) ? 0 : expiresAt,
    connectionLimit: limit > 0 ? limit : 0,
  };
}

/** libpq's `sslmode` as `pg` understands it. `prefer` and `allow` are treated as `require`: never in the clear. */
export function sslOf(sslmode: string): false | Record<string, unknown> {
  switch (sslmode) {
    case "disable":
      return false;
    case "verify-full":
      return { rejectUnauthorized: true };
    case "verify-ca":
      return { rejectUnauthorized: true, checkServerIdentity: () => undefined };
    default:
      return { rejectUnauthorized: false };
  }
}

/**
 * What a failed call to maturad means: the refusal it amounts to (or null), and whether the failure may pass, so that
 * credentials already held may still be used.
 */
export function classify(tenant: string, err: unknown): { refusal: TenantError | null; passing: boolean } {
  if (err instanceof MaturaAPIError) {
    const body = (err.body && typeof err.body === "object" ? err.body : {}) as { type?: unknown; detail?: unknown };
    const name = problemName(body.type);
    const detail = typeof body.detail === "string" ? body.detail : "";
    if (name.endsWith("tenant-suspended")) {
      return { refusal: new TenantSuspended(tenant, detail || "the organisation is suspended", { cause: err }), passing: false };
    }
    if (name.endsWith("tenant-not-ready") || err.status === 404 || err.status === 409) {
      const message = detail || "the organisation's data is not ready yet";
      return { refusal: new TenantNotReady(tenant, message, null, { cause: err }), passing: false };
    }
    // a customer who takes their key away means it: nothing sealed under it is used from memory either
    return { refusal: null, passing: (err.status === 429 || err.status >= 500) && !name.startsWith("tenant-key") };
  }
  // fetch throws TypeError when the server cannot be reached, and TimeoutError when it takes too long
  const name = (err as { name?: string } | null)?.name;
  return { refusal: null, passing: name === "TypeError" || name === "TimeoutError" || name === "AbortError" };
}

/** What a failed fetch means for a tenant's credentials held ({@link HeldCache}). */
export function judge(tenant: string, err: unknown): { answer: unknown; passing: boolean; rememberMs?: number } {
  const { refusal, passing } = classify(tenant, err);
  const answer = refusal ?? err;
  return { answer, passing, ...(answer instanceof TenantError ? { rememberMs: (answer.retryAfter ?? 0) * 1_000 } : {}) };
}

/** Settles as `p` does, or rejects when the signal aborts, whichever is first. */
function abortable<T>(p: Promise<T>, signal: AbortSignal | undefined): Promise<T> {
  if (!signal) return p;
  return new Promise<T>((resolve, reject) => {
    const abort = (): void => reject(signal.reason);
    if (signal.aborted) abort();
    else signal.addEventListener("abort", abort, { once: true });
    p.then(resolve, reject).finally(() => signal.removeEventListener("abort", abort));
  });
}

const ignore = (): void => {};

/**
 * Tenant transactions over `pg`: make one per process.
 *
 * ```ts
 * const tenants = new TenantClients({ api, app: "notes", Pool: pg.Pool });
 * const notes = await tenants.tenantClient(principal, async (db) => (await db.query("SELECT * FROM note")).rows);
 * ```
 */
export class TenantClients {
  private readonly o: TenantClientsOptions;
  private readonly now: () => number;
  private readonly warn: (message: string, err: unknown) => void;
  private readonly cache: HeldCache<Route>;
  private readonly pools = new Map<string, PoolState>(); // least recently used first
  private readonly owned = new Map<string, string>(); // tenant -> the key of the pool that is its alone
  private readonly ending = new Set<Promise<void>>();
  private readonly drained = new Set<PoolState>(); // retired but still in use
  private closed = false;
  private onDrained: (() => void) | undefined;

  constructor(options: TenantClientsOptions) {
    this.o = options;
    this.now = options.now ?? Date.now;
    this.warn = options.onWarning ?? ((message, err) => console.warn(message, err));
    this.cache = new HeldCache({
      maxAgeMs: options.maxAgeMs ?? 60_000,
      now: this.now,
      fetch: async (tenant) => {
        const value = await this.fetch(tenant);
        return { value, expiresAt: value.expiresAt };
      },
      judge,
      changing: (tenant) => new TenantNotReady(tenant, "the organisation's data placement is changing; try again"),
      refused: (tenant) => this.forget(tenant),
      kept: (tenant, err) => this.warn(`matura: cannot refresh the credentials of tenant ${tenant}, using those held`, err),
    });
  }

  private get acquireTimeout(): number {
    return Math.min(this.o.acquireTimeoutMs ?? 5_000, Number(this.o.poolConfig?.["connectionTimeoutMillis"]) || Infinity);
  }

  /** When a pool, and its connections, are closed for want of use. */
  private idle(shared: boolean): number {
    return this.o.idleMs ?? (shared ? 600_000 : 60_000);
  }

  /** How many pools are kept. */
  get poolCount(): number {
    return this.pools.size;
  }

  /**
   * Runs `fn` in a transaction on the tenant's storage (of the principal, or a tenant id for background jobs),
   * committing when it resolves and rolling back when it rejects. The transaction starts with `matura.tenant_id`,
   * `matura.workspace_id`, `matura.user_id`, `application_name` (`app:tenant`) and, in schema mode, `search_path`.
   *
   * Aborting `signal` closes the connection and rejects with the signal's reason; if the commit was already under way,
   * whether it happened is unknown.
   *
   * Throws {@link TenantNotReady}, {@link TenantSuspended} or {@link NoTenant} for a tenant that cannot be served;
   * {@link TenantNotReady} too when no connection came free within `acquireTimeoutMs`, or the database takes no more of
   * them. maturad is not asked again about a tenant it refused for 5 seconds, or until the tenant's next event
   * ({@link handleEvent}).
   */
  async tenantClient<T>(
    who: Principal | string | null | undefined,
    fn: (db: TenantDb) => Promise<T>,
    options: { signal?: AbortSignal } = {},
  ): Promise<T> {
    const { signal } = options;
    const tenant = tenantIdOf(who);
    signal?.throwIfAborted();
    const { route, state, client } = await this.acquire(tenant, signal);
    try {
      const result = await this.transaction(client, who, tenant, route, fn, signal);
      if (route.mode === "shared" && !this.o.allowOwnerRole) await checkRoleOnce(state.pool, this.warn);
      return result;
    } finally {
      this.release(state);
    }
  }

  /**
   * A connection for the tenant. When the server refuses the password, which Matura replaces from time to time
   * (§7.4), the credentials are asked for again and the connection retried, before `fn` runs. The caller releases
   * `state`.
   */
  private async acquire(
    tenant: string, signal: AbortSignal | undefined,
  ): Promise<{ route: Route; state: PoolState; client: PgClient }> {
    for (let attempt = 0; ; attempt++) {
      const route = await abortable(this.cache.get(tenant), signal);
      const state = this.lease(tenant, route);
      let connecting: Promise<PgClient> | undefined;
      let timer: NodeJS.Timeout | undefined;
      try {
        connecting = state.pool.connect();
        const late = new Promise<never>((_, reject) => {
          timer = setTimeout(() => reject(new TenantNotReady(tenant,
            "no connection to the organisation's database came free in time; try again", null,
            { cause: new Error(`no connection within ${this.acquireTimeout} ms`) })), this.acquireTimeout);
        });
        return { route, state, client: await abortable(Promise.race([connecting, late]), signal) };
      } catch (err) {
        connecting?.then((late) => late.release(), ignore); // nobody used it
        this.release(state);
        if (full(err)) {
          throw new TenantNotReady(tenant, "the organisation's database takes no more connections now; try again", null,
            { cause: err });
        }
        const delay = LOGIN_DELAYS_MS[attempt];
        if (!refusedLogin(err) || delay === undefined) throw err;
        await abortable(new Promise((resolve) => setTimeout(resolve, delay)), signal);
        this.cache.expire(tenant, (held) => held.password === route.password);
      } finally {
        clearTimeout(timer);
      }
    }
  }

  private async transaction<T>(
    client: PgClient, who: Principal | string | null | undefined, tenant: string, route: Route,
    fn: (db: TenantDb) => Promise<T>, signal: AbortSignal | undefined,
  ): Promise<T> {
    const shared = route.mode === "shared";
    const principal = typeof who === "string" ? undefined : who ?? undefined;
    let ended = false;
    let released = false;
    const release = (destroy: boolean): void => {
      if (released) return;
      released = true;
      ended = true;
      client.removeListener("error", ignore);
      client.release(destroy);
    };
    const abort = (): void => release(true); // whatever it is doing, the connection is not used again
    client.on("error", ignore); // a connection that dies also fails the query under way
    signal?.addEventListener("abort", abort, { once: true });
    const db: TenantDb = {
      query: <R>(...args: unknown[]): Promise<QueryResult<R>> =>
        ended ? Promise.reject(new Error("the tenant transaction has ended")) : client.query(...args),
    };
    try {
      const work = (async (): Promise<T> => {
        signal?.throwIfAborted();
        await client.query("BEGIN");
        const values = [tenant, principal?.workspaceId ?? "", principal?.userId ?? "", `${this.o.app}:${tenant}`.slice(0, 63)];
        let scope = "SELECT set_config('matura.tenant_id', $1, true), set_config('matura.workspace_id', $2, true), "
          + "set_config('matura.user_id', $3, true), set_config('application_name', $4, true)";
        if (route.mode === "schema") {
          scope += ", set_config('search_path', $5, true)";
          // public is where the provisioner puts the app's extensions; the tenant's role cannot create anything
          // there, and without extensions it may not use it at all
          values.push(`"${route.searchPath.replaceAll('"', '""')}", public`);
        }
        await client.query(scope, values);
        const result = await fn(db);
        ended = true;
        signal?.throwIfAborted();
        const commit = await client.query("COMMIT");
        if (commit?.command === "ROLLBACK") {
          throw new Error("the transaction was rolled back: a statement in it failed");
        }
        return result;
      })();
      let result: T;
      try {
        result = await abortable(work, signal);
      } catch (err) {
        ended = true;
        if (!released) {
          try {
            await client.query("ROLLBACK");
            if (shared) await client.query(RESET);
            release(false);
          } catch {
            release(true);
          }
        }
        throw err;
      }
      if (!released) {
        try {
          if (shared) await client.query(RESET);
          release(false);
        } catch {
          release(true); // committed all the same
        }
      }
      return result;
    } finally {
      signal?.removeEventListener("abort", abort);
      release(true); // a no-op unless something above was skipped
    }
  }

  /** Forget what is cached for a tenant, so the next transaction asks maturad again. Running ones finish. */
  invalidate(tenantId: string): void {
    const tenant = tenantIdOf(tenantId);
    this.cache.forget(tenant);
    this.forget(tenant);
  }

  /**
   * Give every Matura event the app receives (webhook or change feed) to this: a tenant's suspension, a placement
   * change or the app being disabled then takes effect at once in this process.
   */
  handleEvent(event: MaturaEvent): void {
    const object = event.data?.object;
    if (object !== "tenant" && object !== "placement" && object !== "tenant_app") return;
    const payload = event.data?.[object] as Record<string, unknown> | undefined;
    const id = payload?.[object === "tenant" ? "id" : "tenant_id"];
    if (typeof id === "string" && UUID.test(id.toLowerCase())) this.invalidate(id);
  }

  /** Close every pool, waiting for the transactions running. */
  async close(): Promise<void> {
    this.closed = true;
    for (const key of [...this.pools.keys()]) this.retire(key);
    this.owned.clear();
    if (this.drained.size) await new Promise<void>((resolve) => (this.onDrained = resolve));
    await Promise.all(this.ending);
  }

  // --- credentials -------------------------------------------------------------------------------------------------

  private async fetch(tenant: string): Promise<Route> {
    // no retries: credentials already held serve instead, and a request is waiting
    const p = await withoutRetry(() => this.o.api.placement(this.o.app, tenant));
    if (String(p["tenant_id"] ?? "").toLowerCase() !== tenant) {
      throw new RoutingError(`maturad answered with another tenant's placement when asked for ${tenant}`);
    }
    const state = String(p["state"] ?? "unknown");
    if (state !== "ready") {
      throw new TenantNotReady(tenant, `the organisation's data is not ready yet (placement ${state})`, state);
    }
    if (p["manager"] !== "platform") {
      throw new RoutingError(`the app manages tenant ${tenant}'s storage itself: connect to it with your own code`);
    }
    return routeOf(tenant, await withoutRetry(() => this.o.api.credentials(this.o.app, tenant, "runtime")));
  }

  // --- pools -------------------------------------------------------------------------------------------------------

  private lease(tenant: string, route: Route): PoolState {
    if (this.closed) throw new Error("the tenant clients are closed");
    const shared = route.mode === "shared";
    const key = JSON.stringify([shared ? null : tenant, route.mode, route.host, route.port, route.sslmode,
      route.database, route.user, createHash("sha256").update(route.password).digest("hex"),
      shared ? 0 : route.connectionLimit]); // a changed limit gets a new pool
    const previous = this.owned.get(tenant);
    if (previous !== undefined && previous !== key) this.forget(tenant); // new password, server or mode
    let state = this.pools.get(key);
    if (state) {
      this.pools.delete(key);
    } else {
      const extra: Record<string, unknown> = { ...this.o.poolConfig };
      delete extra["connectionString"];
      const pool = new this.o.Pool({
        ssl: sslOf(route.sslmode),
        idleTimeoutMillis: this.idle(shared),
        ...extra,
        // later than acquire() gives up, so that a server that does not answer keeps no place in the pool
        connectionTimeoutMillis: this.acquireTimeout + 1_000,
        host: route.host, port: route.port, database: route.database, user: route.user, password: route.password,
        max: shared ? this.o.sharedMax ?? 10 : this.most(route),
        application_name: this.o.app.slice(0, 63),
      });
      pool.on("error", (err) => this.warn("matura: an idle database connection failed", err));
      state = { pool, shared, leases: 0, usedAt: 0, retired: false };
    }
    this.pools.set(key, state); // most recently used last
    if (!shared) this.owned.set(tenant, key);
    state.leases++;
    state.usedAt = this.now();
    this.sweep();
    return state;
  }

  /** Connections of a schema or database tenant's pool: this process's part of what its role may have, at most. */
  private most(route: Route): number {
    const max = this.o.max ?? 5;
    if (!route.connectionLimit) return max;
    return Math.min(max, Math.max(1, Math.floor(route.connectionLimit / Math.max(this.o.replicas ?? 1, 1))));
  }

  private release(state: PoolState): void {
    state.leases--;
    state.usedAt = this.now();
    if (state.retired && state.leases === 0) {
      this.end(state);
      this.drained.delete(state);
      if (!this.drained.size) this.onDrained?.();
    }
    this.sweep();
  }

  private forget(tenant: string): void {
    const key = this.owned.get(tenant);
    if (key === undefined) return;
    this.owned.delete(tenant);
    this.retire(key);
  }

  /** Take a pool out of use; it is ended once nobody holds it. */
  private retire(key: string): void {
    const state = this.pools.get(key);
    if (!state) return;
    this.pools.delete(key);
    state.retired = true;
    if (state.leases === 0) this.end(state);
    else this.drained.add(state);
  }

  private end(state: PoolState): void {
    const p: Promise<void> = state.pool.end()
      .catch((err) => this.warn("matura: closing a database pool failed", err))
      .finally(() => this.ending.delete(p));
    this.ending.add(p);
  }

  /** End pools unused for their idle time, and the least recently used ones above `maxPools`. */
  private sweep(): void {
    const now = this.now();
    const drop = (key: string): void => {
      for (const [tenant, owned] of this.owned) if (owned === key) this.owned.delete(tenant);
      this.retire(key);
    };
    for (const [key, state] of [...this.pools]) {
      if (state.leases === 0 && now - state.usedAt >= this.idle(state.shared)) drop(key);
    }
    let excess = this.pools.size - (this.o.maxPools ?? 200);
    for (const [key, state] of [...this.pools]) {
      if (excess <= 0) break;
      if (state.leases > 0) continue;
      drop(key);
      excess--;
    }
  }
}
