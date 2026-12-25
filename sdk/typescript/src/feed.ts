// SPDX-License-Identifier: Apache-2.0
/** Reading the app's change feed and snapshots from maturad (contract §7, level 2), and data placement (level 3). */

import { setTimeout as delay } from "node:timers/promises";

import { waitAndUse, type Approval, type ApprovalRequest, type ApprovedOptions } from "./approvals.js";
import { auditKey, type AuditEvent } from "./audit.js";
import { InvalidEvent, PRUNE_BATCH, listedIn, type Contract, type Executor, type MaturaEvent } from "./contract.js";
import { usageBody, type Quota, type TenantEntitlements, type Usage } from "./entitlements.js";
import { DEFAULT_RETRIES, MaturaAPIError, retryAfterSeconds, withRetry, type Answer } from "./errors.js";
import type { DataKey } from "./fields.js";
import type { Revocation, Revocations } from "./revocations.js";
import { RoutingError } from "./tenant.js";

/** The stored cursor is older than the feed keeps (30 days): take a snapshot ({@link Sync.bootstrap}). */
export class CursorExpired extends Error {
  readonly status = 410;
  constructor(message: string) {
    super(message);
    this.name = "CursorExpired";
  }
}

export { MaturaAPIError };

/** How often `Sync` and `TenantSync` prune `matura_inbox` at most, in milliseconds. */
export const PRUNE_EVERY_MS = 3_600_000;
/** The most batches one pruning deletes: the next one goes on. */
export const PRUNE_BATCHES = 10;

export interface ChangesPage {
  items: MaturaEvent[];
  next_cursor: string;
  has_more: boolean;
}

/**
 * A page of the current state, for bootstrap (contract §7). Without a tenant it is the index: `cursor`, `roles`, the
 * `tenants` that have the app enabled and those that left (`tenants_left`); with a tenant, that tenant's state.
 * `next_page` says that more of it follows ({@link MaturaAPI.snapshotPages} reads them all).
 */
export interface Snapshot {
  cursor: string;
  /**
   * The newest version handed out when the page began: a role or tenant the app holds with a version up to it that
   * the whole index does not name was deleted, or left ({@link Contract.reconcile}).
   */
  as_of_version?: number;
  tenant?: Record<string, unknown> | null;
  workspaces?: Record<string, unknown>[];
  users?: Record<string, unknown>[];
  memberships?: Record<string, unknown>[];
  grants?: Record<string, unknown>[];
  placement?: Record<string, unknown> | null;
  roles?: Record<string, unknown>[];
  tenants?: string[] | null;
  tenants_left?: TenantLeft[];
  /** With a tenant: its switch for the app; `disabled` answers the tenant's row only. */
  app_status?: string;
  next_page?: string;
  [k: string]: unknown;
}

/** The app's own account of what it deleted, sent with `placementDeleted` and `bindingDeleted`: names and how many. */
export interface DeletionReport {
  counts: Record<string, number>;
}

/** A tenant that had the app and turned it off, or is being or was deleted, as it is now. */
export interface TenantLeft {
  tenant: Record<string, unknown>;
  app_status: string;
  app_version: number;
}

/** The whole index, its pages put together ({@link MaturaAPI.index}). */
export interface SnapshotIndex {
  /** The first page's: continue the change feed from here. */
  cursor: string;
  as_of_version?: number;
  roles: Record<string, unknown>[];
  tenants: string[];
  tenants_left: TenantLeft[];
}

/** The page size {@link MaturaAPI.snapshotPages} asks for. */
export const SNAPSHOT_PAGE = 1000;
/** The most users one call of the snapshot endpoint names. */
const SNAPSHOT_USERS = 100;

/** Where a tenant's data lives for the app (technical specification §7). */
export interface Placement {
  id: string;
  tenant_id: string;
  app_id: string;
  /** `shared`, `schema` or `database`. */
  mode: string;
  /** `platform` or `app`. */
  manager: string;
  db_server_id?: string | null;
  database_name?: string | null;
  schema_name?: string | null;
  location_label?: string | null;
  /** `requested`, `provisioned`, `ready`, `moving`, `retiring` or `deleted`. */
  state: string;
  error?: string | null;
  dedicated?: boolean;
  version: number;
  [k: string]: unknown;
}

/** Connection for platform-managed storage. Keep it in memory only and ask again after `expires_at`. */
export interface Credentials {
  host: string;
  port: number;
  sslmode: string;
  database: string;
  user: string;
  password: string;
  search_path?: string;
  mode: string;
  expires_at: string;
  /** The most connections the role may have; absent without a limit, and in shared mode. */
  connection_limit?: number;
  [k: string]: unknown;
}

/**
 * One tenant's share of one of the app's services (technical specification §7.9). The binding of the service `main` is
 * the tenant's placement.
 */
export interface Binding {
  id: string;
  tenant_id: string;
  app_id: string;
  service: string;
  /** `postgres` or `valkey`. */
  kind: string;
  /** `shared`, `schema`, `database` or `tenant`. */
  mode: string;
  manager: string;
  instance_id?: string | null;
  database_name?: string | null;
  schema_name?: string | null;
  location_label?: string | null;
  /** valkey: what the tenant's keys and channels start with. */
  key_prefix?: string | null;
  /** `requested`, `provisioned`, `ready`, `retiring`, `deleted` or `failed`. */
  state: string;
  error?: string | null;
  /** What Matura's last check found wrong and could not repair. */
  drift?: string | null;
  dedicated?: boolean;
  version: number;
  [k: string]: unknown;
}

/**
 * Connection of a platform-managed binding under the Service Binding key names. Keep it in memory only, and ask again
 * after `expires_at` or when a login is refused.
 */
export interface BindingCredentials {
  type: string;
  provider: string;
  host: string;
  port: number;
  username: string;
  password: string;
  uri: string;
  /** postgres only. */
  database?: string;
  sslmode: string;
  search_path?: string;
  /** valkey: what every key and channel of the tenant starts with. */
  key_prefix?: string;
  service: string;
  mode: string;
  expires_at: string;
  [k: string]: unknown;
}

export interface StorageRegistration {
  locationLabel: string;
  databaseName?: string;
  schemaName?: string;
}

/** One of the organisations of a token's user, as an app's own switcher shows it (contract §2.4). */
export interface MyTenant {
  id: string;
  /** Name it in `matura_tenant`. */
  slug: string;
  name: string;
  status: string;
  /** The user's role in it. */
  tenant_role: string;
  /** The one an app token was last issued for. */
  last_used: boolean;
  /** Whether it enabled this app. */
  app_enabled: boolean;
  /** Whether a token for this app can be had for it now. */
  selectable: boolean;
  reason?: "suspended" | "pending_deletion" | "app_not_enabled" | "inactive";
  /** A token for it needs a second factor (redirect with `acr_values=2`). */
  requires_mfa: boolean;
  [k: string]: unknown;
}

export interface MaturaAPIOptions {
  /** maturad's base URL, e.g. `https://id.example.com`. */
  baseUrl: string;
  /** The app's client id and secret (HTTP Basic). */
  clientId: string;
  clientSecret: string;
  /** Per-request timeout in milliseconds (default 10000). */
  timeoutMs?: number;
  /** `fetch` implementation (default: the global one). */
  fetch?: typeof fetch;
  /**
   * How often a call that is safe to repeat is made again after 429, 502, 503, 504 or a failed connection (default 3;
   * 0: never). See `errors.ts`.
   */
  maxRetries?: number;
  /** Waits between attempts, for tests. */
  sleep?: (ms: number) => Promise<unknown>;
}

function storageBody(storage: StorageRegistration): Record<string, string> {
  const body: Record<string, string> = { location_label: storage.locationLabel };
  if (storage.databaseName) body["database_name"] = storage.databaseName;
  if (storage.schemaName) body["schema_name"] = storage.schemaName;
  return body;
}

/**
 * maturad's app endpoints, authenticated with the app's client id and secret (HTTP Basic). An error answer throws
 * {@link MaturaAPIError}; calls that are safe to repeat are retried (`maxRetries`).
 */
export class MaturaAPI {
  readonly baseUrl: string;
  private readonly auth: string;
  private readonly timeoutMs: number;
  private readonly fetchImpl: typeof fetch | undefined;
  private readonly maxRetries: number;
  private readonly sleep: (ms: number) => Promise<unknown>;

  constructor(opts: MaturaAPIOptions) {
    this.baseUrl = opts.baseUrl.replace(/\/+$/, "");
    this.auth = "Basic " + Buffer.from(`${opts.clientId}:${opts.clientSecret}`, "utf8").toString("base64");
    this.timeoutMs = opts.timeoutMs ?? 10_000;
    this.fetchImpl = opts.fetch;
    this.maxRetries = Math.max(opts.maxRetries ?? DEFAULT_RETRIES, 0);
    this.sleep = opts.sleep ?? ((ms) => delay(ms));
  }

  private async request<T>(method: string, path: string, opts: { query?: Record<string, string>; body?: unknown; gone?: boolean; authorization?: string; safe?: boolean; key?: string } = {}): Promise<T> {
    // the URL parser resolves "." and ".." away, also when they are escaped, and another call would be made
    const dots = path.split("/").find((part) => part === "." || part === "..");
    if (dots) throw new RangeError(`"${dots}" is no tenant id, app or service`);
    const url = new URL(this.baseUrl + path);
    for (const [k, v] of Object.entries(opts.query ?? {})) url.searchParams.set(k, v);
    const headers: Record<string, string> = { authorization: opts.authorization ?? this.auth, accept: "application/json" };
    let body: string | undefined;
    if (opts.body !== undefined) {
      headers["content-type"] = "application/json";
      body = JSON.stringify(opts.body);
    }
    const f = this.fetchImpl ?? globalThis.fetch;
    const retry = { method, safe: opts.safe ?? false, retries: this.maxRetries, sleep: this.sleep };
    const r = await withRetry(retry, async (extra): Promise<Answer> => {
      const init: RequestInit = { method, headers: { ...headers, ...extra, ...(opts.key ? { "idempotency-key": opts.key } : {}) }, signal: AbortSignal.timeout(this.timeoutMs) };
      if (body !== undefined) init.body = body;
      const response = await f(url, init);
      const text = await response.text();
      let json: unknown = undefined;
      try {
        json = text ? JSON.parse(text) : undefined;
      } catch {
        json = text;
      }
      return { status: response.status, ok: response.ok, retryAfter: response.headers?.get("retry-after") ?? null, text, json };
    });
    const { json, text } = r;
    const detail = (json && typeof json === "object" && "detail" in json ? String((json as { detail: unknown }).detail) : "") || text;
    if (r.status === 410 && opts.gone) throw new CursorExpired(detail || "cursor expired");
    if (!r.ok) {
      throw new MaturaAPIError(r.status, json, `${method} ${url.pathname}: HTTP ${r.status}${detail ? `: ${detail}` : ""}`,
        retryAfterSeconds(r.retryAfter));
    }
    return json as T;
  }

  private static seg(v: string): string {
    return encodeURIComponent(v);
  }

  private placementPath(app: string, tenantId: string): string {
    return `/v1/apps/${MaturaAPI.seg(app)}/placements/${MaturaAPI.seg(tenantId)}`;
  }

  /**
   * The organisations of the user whose access token this app received: the one used last first when it can be
   * chosen, then the other selectable ones, then the rest. Sends the user's token, not the app's secret, and answers
   * for the token's app only; an agent's token lists its own organisation only. Throws {@link MaturaAPIError} (401)
   * for a refused token.
   */
  async myTenants(userToken: string): Promise<MyTenant[]> {
    if (!userToken) throw new TypeError("myTenants needs the user's access token");
    const r = await this.request<{ items: MyTenant[] }>("GET", "/v1/me/tenants", { authorization: `Bearer ${userToken}` });
    return r.items;
  }

  /** Changes after `after` (an opaque cursor from `next_cursor`), in commit order. Throws {@link CursorExpired}. */
  changes(app: string, after?: string | null, limit = 500): Promise<ChangesPage> {
    const query: Record<string, string> = { limit: String(limit) };
    if (after) query["cursor"] = after;
    return this.request("GET", `/v1/apps/${MaturaAPI.seg(app)}/changes`, { query, gone: true });
  }

  /** Without `tenant`: the index (cursor, tenants that enabled the app, roles). With it: that tenant's state. */
  /** Recent token revocations for the app (technical specification §21). */
  revocations(app: string): Promise<{ items: Revocation[]; window_seconds?: number }> {
    return this.request("GET", `/v1/apps/${MaturaAPI.seg(app)}/revocations`);
  }

  snapshot(app: string, tenant?: string | null, opts: { limit?: number; page?: string } = {}): Promise<Snapshot> {
    const query: Record<string, string> = {};
    if (tenant) query["tenant"] = tenant;
    if (opts.limit) query["limit"] = String(opts.limit);
    if (opts.page) query["page"] = opts.page;
    return this.request("GET", `/v1/apps/${MaturaAPI.seg(app)}/snapshot`, { query });
  }

  /**
   * Every page of a snapshot, in order: apply each as it comes, in a transaction of its own, and continue the change
   * feed from the first page's `cursor`. Without `limit` per page a snapshot above 5,000 rows is refused
   * (`too-many-rows`), so this always pages.
   */
  async *snapshotPages(app: string, tenant?: string | null, limit = SNAPSHOT_PAGE): AsyncGenerator<Snapshot> {
    let page: string | undefined;
    for (;;) {
      const snap = await this.snapshot(app, tenant, { limit, ...(page ? { page } : {}) });
      yield snap;
      const following = snap.next_page;
      if (!following) return;
      if (following === page) throw new Error(`matura: the snapshot of ${tenant ?? "the index"} does not move on from ${page}`);
      page = following;
    }
  }

  /**
   * The user rows, as a snapshot carries them, of those of these users who are members of the tenant, in calls of at most
   * 100 ids. Users who are not members are left out. A maturad that does not know the call yet answers with the whole
   * snapshot, which is then read a page at a time when it is large.
   */
  async snapshotUsers(app: string, tenantId: string, users: string[]): Promise<Record<string, unknown>[]> {
    const missing = new Set(users.map((u) => u.toLowerCase()));
    const out: Record<string, unknown>[] = [];
    const take = (snap: Snapshot): void => {
      if (String(snap.tenant?.["id"] ?? "").toLowerCase() !== tenantId.toLowerCase()) {
        throw new RoutingError(`maturad answered with another tenant's users when asked for ${tenantId}`);
      }
      for (const u of snap.users ?? []) if (missing.delete(String(u["id"]).toLowerCase())) out.push(u);
    };
    for (let i = 0; i < users.length; i += SNAPSHOT_USERS) {
      const query = { tenant: tenantId, users: users.slice(i, i + SNAPSHOT_USERS).join(",") };
      let snap: Snapshot;
      try {
        snap = await this.request<Snapshot>("GET", `/v1/apps/${MaturaAPI.seg(app)}/snapshot`, { query });
      } catch (err) {
        if (!(err instanceof MaturaAPIError && err.problem === "too-many-rows")) throw err;
        for await (const page of this.snapshotPages(app, tenantId)) {
          take(page);
          if (!missing.size) break;
        }
        return out;
      }
      take(snap);
    }
    return out;
  }

  /** The whole index, its pages put together: the first page's cursor, version and roles, and every tenant entry. */
  async index(app: string, limit = SNAPSHOT_PAGE): Promise<SnapshotIndex> {
    let out: SnapshotIndex | undefined;
    for await (const p of this.snapshotPages(app, null, limit)) {
      out ??= { cursor: String(p.cursor), ...(p.as_of_version !== undefined ? { as_of_version: p.as_of_version } : {}),
        roles: p.roles ?? [], tenants: [], tenants_left: [] };
      out.tenants.push(...(p.tenants ?? []));
      out.tenants_left.push(...(p.tenants_left ?? []));
    }
    if (!out) throw new Error("matura: the snapshot index has no page");
    return out;
  }

  // --- data placement (technical specification §7, level 3) ---

  /** Where the tenant's data lives: mode, manager, state (requested, provisioned, ready, retiring, deleted). */
  placement(app: string, tenantId: string): Promise<Placement> {
    return this.request("GET", this.placementPath(app, tenantId));
  }

  /** Record storage the app created itself (manager `app`); the placement becomes `provisioned`. */
  registerPlacement(app: string, tenantId: string, storage: StorageRegistration): Promise<Placement> {
    return this.request("PUT", this.placementPath(app, tenantId), { body: storageBody(storage) });
  }

  /**
   * Connection for platform-managed storage. `migrate` returns the role that owns the tables (different from the
   * runtime role in shared mode). Keep it in memory only and ask again after `expires_at`.
   */
  credentials(app: string, tenantId: string, purpose: "runtime" | "migrate" = "runtime"): Promise<Credentials> {
    return this.request("POST", this.placementPath(app, tenantId) + "/credentials", { body: { purpose }, safe: true });
  }

  /** The app migrated the tenant's storage and serves it. */
  placementReady(app: string, tenantId: string): Promise<Placement> {
    return this.request("POST", this.placementPath(app, tenantId) + ":ready");
  }

  /**
   * The app deleted a retiring tenant's data; Matura then drops platform-managed storage. `report` is the app's own
   * account of what it deleted, shown as the app's words (at most 200 names of 1 to 64 characters of `a-z0-9_.-`, each a
   * whole number of zero or more).
   */
  placementDeleted(app: string, tenantId: string, report?: DeletionReport): Promise<Placement> {
    return this.request("POST", this.placementPath(app, tenantId) + ":deleted", report ? { body: { report } } : {});
  }

  // --- bindings: each tenant's share of each service the app declares (technical specification §7.9) ---

  private bindingsPath(app: string, service?: string): string {
    return `/v1/apps/${MaturaAPI.seg(app)}/bindings` + (service === undefined ? "" : "/" + MaturaAPI.seg(service));
  }

  /** The tenant's binding of each of the app's services, `main` first. */
  async bindings(app: string, tenantId: string): Promise<Binding[]> {
    const r = await this.request<{ items: Binding[] }>("GET", this.bindingsPath(app), { query: { tenant: tenantId } });
    return r.items;
  }

  /** The tenant's binding of one service. */
  binding(app: string, tenantId: string, service: string): Promise<Binding> {
    return this.request("GET", this.bindingsPath(app, service), { query: { tenant: tenantId } });
  }

  /** Record storage the app created itself for a service; the binding becomes `provisioned`. */
  registerBinding(app: string, tenantId: string, service: string, storage: StorageRegistration): Promise<Binding> {
    return this.request("PUT", this.bindingsPath(app, service), { body: { tenant: tenantId, ...storageBody(storage) } });
  }

  /** The app migrated the binding's storage and serves it. */
  bindingReady(app: string, tenantId: string, service: string): Promise<Binding> {
    return this.request("POST", this.bindingsPath(app, service) + ":ready", { body: { tenant: tenantId } });
  }

  /**
   * The app deleted a retiring binding's data. Where an operator registered a check login for the service, the binding
   * stays `retiring` until Matura's own count of the organisation's rows is zero. `report` is the app's own account of
   * what it deleted ({@link DeletionReport}).
   */
  bindingDeleted(app: string, tenantId: string, service: string, report?: DeletionReport): Promise<Binding> {
    return this.request("POST", this.bindingsPath(app, service) + ":deleted", { body: { tenant: tenantId, ...(report ? { report } : {}) } });
  }

  /**
   * Connection of a tenant's platform-managed binding. `migrate` returns the role that owns the tables. Keep it in
   * memory only and ask again after `expires_at`.
   */
  async bindingCredentials(app: string, tenantId: string, service: string,
    purpose: "runtime" | "migrate" = "runtime"): Promise<BindingCredentials> {
    // an empty tenant must not turn into a request for the app binding, which no tenant narrows
    if (!tenantId) throw new TypeError("a tenant id is required; appBindingCredentials asks for the app binding");
    return this.request("POST", this.bindingsPath(app, service) + "/credentials",
      { body: { tenant: tenantId, purpose }, safe: true });
  }

  /**
   * Connection of the app binding: what the app's shared tenants use, for work that belongs to no tenant. It is not
   * narrowed to any tenant.
   */
  appBindingCredentials(app: string, service: string,
    purpose: "runtime" | "migrate" = "runtime"): Promise<BindingCredentials> {
    return this.request("POST", this.bindingsPath(app, service) + "/credentials", { body: { purpose }, safe: true });
  }

  // --- entitlements, usage and quotas (technical specification §22; see EntitlementCache) ---

  /** The tenant's plan, features and this app's meters. */
  entitlements(app: string, tenantId: string): Promise<TenantEntitlements> {
    return this.request("GET", this.tenantPath(app, tenantId) + "/entitlements");
  }

  /** Report usage (at most 1000 events); answers `"recorded"` or `"duplicate"` for each event id. */
  async recordUsage(app: string, tenantId: string, events: Usage[]): Promise<Record<string, "recorded" | "duplicate">> {
    const r = await this.request<{ results: { id: string; status: "recorded" | "duplicate" }[] }>("POST",
      this.tenantPath(app, tenantId) + "/usage", { body: { events: events.map(usageBody) }, safe: true });
    return Object.fromEntries(r.results.map((x) => [x.id, x.status]));
  }

  /**
   * Take `usage.quantity` of a meter if the tenant's plan allows it, atomically: call it before the work. A repeat with
   * the same id consumes nothing more.
   */
  async consumeQuota(app: string, tenantId: string, usage: Usage): Promise<Quota> {
    const r = await this.request<Quota>("POST", this.tenantPath(app, tenantId) + "/quota:consume",
      { body: usageBody(usage), safe: true });
    return { ...r, duplicate: r.duplicate ?? false };
  }

  // --- the app's own actions in the audit log (technical specification §13.5; see auditQueue) ---

  /**
   * Write the app's own actions into the organisation's audit log: 1 to 50 events, all or none; each needs an `id`.
   * Answers how many were recorded. The same events sent again within 24 hours are recorded once. `auditQueue` sends
   * them beside the request.
   */
  async recordAudit(app: string, tenantId: string, events: AuditEvent[]): Promise<number> {
    const body = { events };
    const r = await this.request<{ recorded: number }>("POST", this.tenantPath(app, tenantId) + "/audit",
      { body, key: auditKey(tenantId, body) });
    return r.recorded;
  }

  // --- a person's approval of what an agent wants to do (technical specification §20.6) ---

  /** Ask a person to approve what an agent wants to do. The same request again answers it as it is now. */
  async requestApproval(app: string, tenantId: string, r: ApprovalRequest): Promise<Approval> {
    return this.request("POST", this.tenantPath(app, tenantId) + "/approvals", {
      body: { id: r.id, person_id: r.person, agent_id: r.agent, permission: r.permission, summary: r.summary, expires_in: r.expiresIn },
      safe: true,
    });
  }

  /** How a request stands, by the app's id for it. */
  async getApproval(app: string, tenantId: string, id: string): Promise<Approval> {
    return this.request("GET", `${this.tenantPath(app, tenantId)}/approvals/${encodeURIComponent(id)}`);
  }

  /**
   * Use an approval, which works once: act only when this resolves. Throws `MaturaAPIError` with `problem`
   * `approval-not-usable` when it is not approved, ran out or was used, or when the person or the agent no longer holds
   * the permission.
   */
  async useApproval(app: string, tenantId: string, id: string): Promise<Approval> {
    return this.request("POST", `${this.tenantPath(app, tenantId)}/approvals/${encodeURIComponent(id)}:use`);
  }

  /**
   * Wait for the person's answer and use the approval. True only when that succeeded: go on then, once. False after a
   * refusal, when the request ran out or was used, and after `timeoutMs` (the request waits on then, and this may be
   * called again).
   */
  async approved(app: string, tenantId: string, id: string, options: ApprovedOptions = {}): Promise<boolean> {
    return waitAndUse(this, app, tenantId, id, options);
  }

  // --- data keys for field encryption (technical specification §9.2; FieldCipher uses these) ---

  /** A fresh data key of the tenant. Keep the plaintext in memory only. */
  async newDataKey(app: string, tenantId: string): Promise<DataKey> {
    const r = await this.request<{ plaintext: string; wrapped: string; key_version: number }>("POST",
      this.tenantPath(app, tenantId) + "/data-keys", { safe: true });
    return { plaintext: Buffer.from(r.plaintext, "base64"), wrapped: Buffer.from(r.wrapped, "base64"), keyVersion: r.key_version };
  }

  /** The data key sealed in `wrapped`. maturad answers 410 once the tenant's keys are destroyed. */
  async unwrapDataKey(app: string, tenantId: string, wrapped: Uint8Array): Promise<Buffer> {
    const r = await this.request<{ plaintext: string }>("POST", this.tenantPath(app, tenantId) + "/data-keys:unwrap",
      { body: { wrapped: Buffer.from(wrapped).toString("base64") }, safe: true });
    return Buffer.from(r.plaintext, "base64");
  }

  // --- fine-grained permissions (technical specification §18); maturad answers 501 without OpenFGA ---

  private tenantPath(app: string, tenantId: string): string {
    return `/v1/apps/${MaturaAPI.seg(app)}/tenants/${MaturaAPI.seg(tenantId)}`;
  }

  /** Add and remove tuples in the tenant, all or nothing (at most 100 together). Repeating either is harmless. */
  writeRelations(app: string, tenantId: string, change: { writes?: RelationTuple[]; deletes?: RelationTuple[] }): Promise<{ written: number; deleted: number }> {
    return this.request("POST", this.tenantPath(app, tenantId) + "/relations",
      { body: { writes: change.writes ?? [], deletes: change.deletes ?? [] }, safe: true });
  }

  /** Whether `user` has `relation` on `object` in the tenant. */
  async check(app: string, tenantId: string, user: string, relation: string, object: string, opts?: CheckOptions): Promise<boolean> {
    const r = await this.request<{ allowed: boolean }>("POST", this.tenantPath(app, tenantId) + ":check",
      { body: permissionQuery({ user, relation, object }, opts), safe: true });
    return r.allowed;
  }

  /** Up to 50 checks, answered in order. */
  async batchCheck(app: string, tenantId: string, checks: RelationTuple[], opts?: CheckOptions): Promise<CheckResult[]> {
    const r = await this.request<{ results: CheckResult[] }>("POST", this.tenantPath(app, tenantId) + ":batch-check",
      { body: permissionQuery({ checks }, opts), safe: true });
    return r.results;
  }

  /** The objects (`type:id`) of `type` on which `user` has `relation` in the tenant. */
  async listObjects(app: string, tenantId: string, user: string, relation: string, type: string, opts?: CheckOptions): Promise<string[]> {
    const r = await this.request<{ objects: string[] }>("POST", this.tenantPath(app, tenantId) + ":list-objects",
      { body: permissionQuery({ user, relation, type }, opts), safe: true });
    return r.objects;
  }

  /** Who has `relation` on `object` in the tenant: `user:<id>` (or `userType`, such as `group`), `type:*` if public. */
  async listUsers(app: string, tenantId: string, object: string, relation: string, userType = "user", opts?: CheckOptions): Promise<string[]> {
    const r = await this.request<{ users: string[] }>("POST", this.tenantPath(app, tenantId) + ":list-users",
      { body: permissionQuery({ object, relation, user_type: userType }, opts), safe: true });
    return r.users;
  }
}

/**
 * A relationship: `user` has `relation` on `object`. Objects are `type:id` of a type in the app's authorization model;
 * users are `user:<id>`, `type:id#relation` (for example `role:editor#assignee`) or `type:*`.
 */
export interface RelationTuple {
  user: string;
  relation: string;
  object: string;
}

export interface CheckOptions {
  /** Tuples that count for this request only. */
  contextual?: RelationTuple[];
  /** Skip OpenFGA's cache, to read a tuple written just before. */
  fresh?: boolean;
}

export interface CheckResult {
  allowed: boolean;
  /** Set when this check could not be evaluated. */
  error?: string;
}

function permissionQuery(body: Record<string, unknown>, opts: CheckOptions = {}): Record<string, unknown> {
  if (opts.contextual?.length) body["contextual_tuples"] = opts.contextual;
  if (opts.fresh) body["consistency"] = "higher";
  return body;
}

/** Turn a snapshot into events the contract applies with the same version rule (no event ids: not de-duplicated). */
export function snapshotEvents(snap: Snapshot): MaturaEvent[] {
  const ev = (obj: string, typ: string, payload: Record<string, unknown>): MaturaEvent => ({
    type: `matura.${typ}`,
    data: { object: obj, version: (payload["version"] as number | undefined) ?? 0, [obj]: payload },
  });
  const out: MaturaEvent[] = (snap.roles ?? []).map((r) => ev("app_role", "app.role.updated", r));
  if (snap.tenant) out.push(ev("tenant", "tenant.updated", snap.tenant));
  for (const w of snap.workspaces ?? []) out.push(ev("workspace", "workspace.updated", w));
  for (const m of snap.memberships ?? []) out.push(ev("membership", "membership.updated", m));
  for (const u of snap.users ?? []) out.push(ev("user", "user.updated", u));
  for (const g of snap.grants ?? []) out.push(ev("grant", "grant.added", g));
  if (snap.placement) out.push(ev("placement", "placement.updated", snap.placement));
  return out;
}

/** Runs `fn` in one database transaction (commit when it resolves, roll back when it throws). */
export type Transaction = <T>(fn: (db: Executor) => Promise<T>) => Promise<T>;

export interface SyncOptions {
  api: MaturaAPI;
  /** The app's slug (its client id), as in `/v1/apps/{app}/changes`. */
  app: string;
  contract: Contract;
  transaction: Transaction;
  /** `matura_sync_cursor.stream` (default `changes`). */
  stream?: string;
  /** Page size for the change feed (default 500). */
  limit?: number;
  /** Page size for snapshots (default {@link SNAPSHOT_PAGE}). */
  snapshotLimit?: number;
  /** Gets each `matura.revocation.created` event the feed carries. */
  revocations?: Revocations;
  /** Milliseconds since the epoch, for tests. */
  now?: () => number;
}

/** What one catch-up of {@link Sync} did. */
export interface FeedReport {
  /** Events that were new. */
  applied: number;
  /** Event id: why it is invalid. It is not tried again. */
  skipped: Record<string, string>;
  /** Tenant: why its events wait. The next catch-up tries again. */
  blocked: Record<string, string>;
}

function newFeedReport(): FeedReport {
  return { applied: 0, skipped: {}, blocked: {} };
}

function addReport(to: FeedReport, from: FeedReport): void {
  to.applied += from.applied;
  Object.assign(to.skipped, from.skipped);
  Object.assign(to.blocked, from.blocked);
}

function tenantOf(event: MaturaEvent): string {
  return typeof event["tenantid"] === "string" ? event["tenantid"].toLowerCase() : "";
}

function why(err: unknown): string {
  return (err as Error | null)?.message || String(err);
}

/**
 * Keeps the contract tables current from the feed: `bootstrap` once, then `catchUp` at start-up and hourly.
 * Each page is applied and its cursor stored in one transaction, so a crash repeats at most one page.
 *
 * One tenant holds nobody back: when an event of a tenant cannot be applied (its hook fails, say), that tenant's events
 * wait, in order, and the others go on. Its place in the feed is kept in `matura_sync_cursor`, under `blocked:<tenant>`,
 * and the next catch-up starts with it. An event that lacks what the contract needs is skipped.
 */
export class Sync {
  readonly api: MaturaAPI;
  readonly app: string;
  readonly contract: Contract;
  private readonly transaction: Transaction;
  private readonly stream: string;
  /** What the streams of blocked tenants start with; the tenant's id follows. */
  private readonly blockedPrefix: string;
  private readonly limit: number;
  private readonly snapshotLimit: number;
  private readonly revocations: Revocations | undefined;
  private readonly now: () => number;
  private prunedAt: number | undefined;

  constructor(opts: SyncOptions) {
    this.api = opts.api;
    this.app = opts.app;
    this.contract = opts.contract;
    this.transaction = opts.transaction;
    this.stream = opts.stream ?? "changes";
    this.blockedPrefix = this.stream === "changes" ? "blocked:" : `${this.stream}:blocked:`;
    this.limit = opts.limit ?? 500;
    this.snapshotLimit = opts.snapshotLimit ?? SNAPSHOT_PAGE;
    this.revocations = opts.revocations;
    this.now = opts.now ?? Date.now;
  }

  /** Forget old event ids, at most once an hour, in transactions of their own; a failure waits for the next. */
  private async prune(): Promise<void> {
    const now = this.now();
    if (this.prunedAt !== undefined && now - this.prunedAt < PRUNE_EVERY_MS) return;
    this.prunedAt = now;
    try {
      for (let i = 0; i < PRUNE_BATCHES; i++) {
        if ((await this.transaction((db) => this.contract.pruneInbox(db))) < PRUNE_BATCH) break;
      }
    } catch (err) {
      console.warn("matura: pruning matura_inbox failed", err);
    }
  }

  /**
   * Snapshot every tenant that has the app, a page at a time, each page applied in a transaction of its own; give the
   * tenants that left the events they missed ({@link Contract.applyLeft}); repair what a snapshot cannot carry as
   * rows, deleted roles and purged tenants ({@link Contract.reconcile}); then store the cursor of the index's first
   * page.
   */
  async bootstrap(): Promise<string> {
    let index: SnapshotIndex | undefined;
    for await (const page of this.api.snapshotPages(this.app, null, this.snapshotLimit)) {
      const first = index === undefined;
      index ??= { cursor: String(page.cursor), ...(page.as_of_version !== undefined ? { as_of_version: page.as_of_version } : {}),
        roles: page.roles ?? [], tenants: [], tenants_left: [] };
      const left = page.tenants_left ?? [];
      index.tenants.push(...(page.tenants ?? []));
      index.tenants_left.push(...left.map((l) => ({ ...l, tenant: { id: l.tenant["id"] } }))); // ids suffice from here
      // every page carries the roles: the first page's are applied
      const events = snapshotEvents(first ? page : { ...page, roles: [] });
      await this.transaction(async (db) => {
        for (const e of events) await this.contract.apply(db, e, { dedupe: false });
        await this.contract.applyLeft(db, this.app, left);
      });
    }
    if (!index) throw new Error("matura: the snapshot index has no page");
    for (const tid of index.tenants) {
      try {
        for await (const page of this.api.snapshotPages(this.app, tid, this.snapshotLimit)) {
          await this.transaction(async (db) => {
            for (const e of snapshotEvents({ ...page, roles: [] })) await this.contract.apply(db, e, { dedupe: false });
          });
        }
      } catch (err) {
        if (!(err instanceof MaturaAPIError && err.status === 404)) throw err; // gone since the index was read
      }
    }
    const done = index;
    await this.transaction(async (db) => {
      await this.contract.reconcile(db, done, listedIn(done));
      // every tenant is as the snapshot has it: none waits for an event any more
      await db.query(`DELETE FROM matura_sync_cursor WHERE ${this.isBlocked()}`, [this.blockedPrefix]);
      await this.contract.saveCursor(db, done.cursor, this.stream);
    });
    return done.cursor;
  }

  /** The condition on `stream` for the places of blocked tenants; its parameter is the prefix. */
  private isBlocked(): string {
    return `substr(stream, 1, ${this.blockedPrefix.length}) = ${this.param(1)}`;
  }

  private param(n: number): string {
    return this.contract.dialect === "postgresql" ? `$${n}` : "?";
  }

  /**
   * {@link catchUpReport} for callers that only count the new events: it logs the events skipped and the tenants blocked.
   */
  async catchUp(maxPages = 1000): Promise<number> {
    const report = await this.catchUpReport(maxPages);
    for (const [id, reason] of Object.entries(report.skipped)) console.warn(`matura: skipped the invalid event ${id}: ${reason}`);
    for (const [tenant, reason] of Object.entries(report.blocked)) {
      console.error(`matura: the events of tenant ${tenant} wait for the next catch-up: ${reason}`);
    }
    return report.applied;
  }

  /**
   * Apply every change after the stored cursor, after those that blocked tenants wait for, prune `matura_inbox` now and
   * then, and say what was done. It rejects with what concerns every tenant: maturad or the database cannot be reached,
   * or an event of no tenant cannot be applied.
   */
  async catchUpReport(maxPages = 1000): Promise<FeedReport> {
    const report = newFeedReport();
    const start = await this.transaction(async (db) => ({
      cursor: await this.contract.cursor(db, this.stream),
      blocked: (await db.query(`SELECT stream, cursor FROM matura_sync_cursor WHERE ${this.isBlocked()} ORDER BY stream`,
        [this.blockedPrefix])).rows ?? [],
    }));
    let cursor: string;
    if (start.cursor === null) {
      cursor = await this.bootstrap();
    } else {
      cursor = start.cursor;
      for (const row of start.blocked) {
        const tenant = String(row["stream"]).slice(this.blockedPrefix.length);
        try {
          await this.resume(tenant, String(row["cursor"]), cursor, maxPages, report);
        } catch (err) {
          if (!(err instanceof CursorExpired)) throw err;
          try {
            cursor = await this.bootstrap(); // the feed no longer has what it waits for
          } catch (failed) {
            report.blocked[tenant] = why(failed); // the others go on
            continue;
          }
          report.blocked = {};
          break;
        }
      }
    }
    for (let i = 0; i < maxPages; i++) {
      let page: ChangesPage;
      try {
        page = await this.api.changes(this.app, cursor, this.limit);
      } catch (err) {
        if (err instanceof CursorExpired) {
          cursor = await this.bootstrap();
          report.blocked = {};
          continue;
        }
        throw err;
      }
      const from = cursor;
      const next = String(page.next_cursor);
      addReport(report, await this.transaction(async (db) => {
        const part = newFeedReport();
        for (const e of page.items ?? []) {
          if (!e) continue;
          this.revocations?.apply(e as Record<string, unknown>);
          const tenant = tenantOf(e);
          if (Object.hasOwn(report.blocked, tenant) || Object.hasOwn(part.blocked, tenant)) continue;
          await this.applyOne(db, e, part);
          if (!Object.hasOwn(part.blocked, tenant)) continue;
          // from this page on; where another process already has it waiting since earlier, from there
          await db.query("INSERT INTO matura_sync_cursor (stream, cursor, synced_at) "
            + `VALUES (${this.param(1)}, ${this.param(2)}, ${this.param(3)}) ON CONFLICT (stream) DO NOTHING`,
          [this.blockedPrefix + tenant, from, new Date().toISOString()]);
        }
        await this.contract.saveCursor(db, next, this.stream);
        return part;
      }));
      cursor = next;
      if (!page.has_more) break;
    }
    await this.prune();
    return report;
  }

  /**
   * Apply one event in a savepoint. An invalid event is noted as skipped, the failure of a tenant's event as blocking that
   * tenant; what is thrown stops the feed.
   */
  private async applyOne(db: Executor, event: MaturaEvent, report: FeedReport): Promise<void> {
    await db.query("SAVEPOINT matura_event", []);
    try {
      const isNew = await this.contract.apply(db, event);
      await db.query("RELEASE SAVEPOINT matura_event", []);
      if (isNew) report.applied++;
    } catch (err) {
      try {
        await db.query("ROLLBACK TO SAVEPOINT matura_event", []);
      } catch {
        throw err; // the connection is gone: nobody's event is at fault
      }
      const tenant = tenantOf(event);
      if (err instanceof InvalidEvent) report.skipped[String(event.id ?? "")] = why(err);
      else if (tenant) report.blocked[tenant] = why(err);
      else throw err;
    }
  }

  /** Give a blocked tenant the events it waits for, up to the cursor the others are at or the end of the feed. */
  private async resume(tenant: string, cursor: string, others: string, maxPages: number, report: FeedReport): Promise<void> {
    const stream = this.blockedPrefix + tenant;
    for (let i = 0; i < maxPages; i++) {
      const page = await this.api.changes(this.app, cursor, this.limit);
      const from = cursor;
      const next = String(page.next_cursor);
      const done = !page.has_more || next === others;
      const part = await this.transaction(async (db) => {
        const p = newFeedReport();
        for (const e of page.items ?? []) {
          if (!e || tenantOf(e) !== tenant) continue;
          await this.applyOne(db, e, p);
          if (Object.hasOwn(p.blocked, tenant)) return p; // it stays at the start of this page
        }
        if (done) { // unless another process moved it meanwhile
          await db.query(`DELETE FROM matura_sync_cursor WHERE stream = ${this.param(1)} AND cursor = ${this.param(2)}`, [stream, from]);
        } else {
          await this.contract.saveCursor(db, next, stream);
        }
        return p;
      });
      addReport(report, part);
      if (done || Object.hasOwn(part.blocked, tenant)) return;
      cursor = next;
    }
    report.blocked[tenant] = "it has not caught up yet";
  }
}
