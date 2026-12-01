// SPDX-License-Identifier: Apache-2.0
/**
 * The names a tenant may use in a `valkey` service of the app (technical specification §7.9.7), with the login for
 * them, for whichever client library the app uses. What was fetched for a tenant is only ever used for that tenant.
 *
 * Start **every** key and channel with {@link KeySpace.key} and {@link KeySpace.channel}. In the `shared` mode all
 * shared tenants log in as the same user, and the prefix these add is the only thing that keeps them apart: a name
 * written by hand reaches another tenant's data. In the `tenant` mode the server refuses it.
 */

import type { MaturaEvent } from "./contract.js";
import { withoutRetry } from "./errors.js";
import type { BindingCredentials } from "./feed.js";
import type { Principal } from "./principal.js";
import { classify, RoutingError, TenantError, TenantNotReady, tenantIdOf } from "./tenant.js";

/** The login of a tenant's `valkey` binding. Keep it in memory only. */
export interface CacheLogin {
  host: string;
  port: number;
  /** `disable`, `require` (encrypted, the server not verified) or `verify-full`. */
  sslmode: "disable" | "require" | "verify-full";
  username: string;
  password: string;
  uri: string;
  mode: "shared" | "tenant";
  expiresAt: number;
}

/** One tenant's part of a service: what its keys and channels start with, and how to log in. */
export class KeySpace {
  constructor(
    readonly tenantId: string,
    /** What every key and channel of the tenant starts with. On a cluster it is a hash tag. */
    readonly prefix: string,
    readonly login: CacheLogin,
  ) {}

  /** Whether the instance is a cluster. */
  get cluster(): boolean {
    return this.prefix.startsWith("{");
  }

  /** The tenant's key of this name. */
  key(name: string): string {
    return this.prefix + name;
  }

  /** The tenant's channel of this name. */
  channel(name: string): string {
    return this.prefix + name;
  }

  /**
   * A key or channel without the prefix, for example of a received message's channel. Throws for one that is not this
   * tenant's.
   */
  name(full: string): string {
    if (!full.startsWith(this.prefix)) {
      throw new RangeError(`${JSON.stringify(full.slice(0, 128))} is not a key or channel of this tenant`);
    }
    return full.slice(this.prefix.length);
  }

  /**
   * The pattern that matches all of the tenant's channels, for `PSUBSCRIBE`: in the `tenant` mode only, where it is
   * the only pattern the server lets the user subscribe to. The shared user may not narrow a pattern to one tenant:
   * subscribe to channels by name there.
   */
  pattern(): string {
    if (this.login.mode !== "tenant") {
      throw new Error("a shared-mode tenant cannot subscribe by pattern: name its channels with channel()");
    }
    return this.prefix + "*";
  }
}

/** What {@link TenantKeys} needs of {@link MaturaAPI}. */
export interface BindingSource {
  bindingCredentials(app: string, tenantId: string, service: string,
    purpose?: "runtime" | "migrate"): Promise<BindingCredentials>;
}

export interface TenantKeysOptions {
  /** A {@link MaturaAPI}. */
  api: BindingSource;
  /** The app's slug. */
  app: string;
  /** The `valkey` service of the manifest (default `cache`). */
  service?: string;
  /** Credentials are asked for again after this (default 60 s), or at `expires_at` if sooner. */
  maxAgeMs?: number;
  /** Refreshes that failed while credentials held are still used (default `console.warn`). */
  onWarning?: (message: string, err: unknown) => void;
  /** Milliseconds since the epoch, for tests. */
  now?: () => number;
}

interface Entry {
  space: KeySpace;
  refreshAt: number;
  staleUntil: number;
}

const RETRY_MS = 5_000;
/** Credentials held are used no longer than this while maturad cannot be reached. */
const STALE_MS = 3_600_000;

function spaceOf(tenant: string, c: BindingCredentials): KeySpace {
  const text = (k: string): string => (typeof c[k] === "string" ? (c[k] as string) : "");
  const mode = text("mode");
  if (text("type") !== "redis" || (mode !== "shared" && mode !== "tenant")) {
    throw new RoutingError(`the credentials for tenant ${tenant} are not a cache's (type ${JSON.stringify(c["type"])}, `
      + `mode ${JSON.stringify(mode)}): is the service of kind valkey?`);
  }
  const port = Number(c["port"]);
  if (!text("host") || !Number.isInteger(port) || port <= 0 || !text("username") || !text("password")) {
    throw new RoutingError(`the credentials for tenant ${tenant} are incomplete`);
  }
  const sslmode = text("sslmode") || "verify-full";
  if (sslmode !== "disable" && sslmode !== "require" && sslmode !== "verify-full") {
    throw new RoutingError(`the credentials for tenant ${tenant} have the unknown sslmode ${JSON.stringify(sslmode)}`);
  }
  const prefix = text("key_prefix");
  // a prefix that does not end with this tenant's id would put its keys among others'
  if (!prefix.endsWith(`:${tenant}:`) && !prefix.endsWith(`:${tenant}}:`)) {
    throw new RoutingError(`the credentials for tenant ${tenant} carry another key prefix: ${JSON.stringify(prefix)}`);
  }
  const expiresAt = Date.parse(text("expires_at"));
  return new KeySpace(tenant, prefix, {
    host: text("host"), port, sslmode, username: text("username"), password: text("password"), uri: text("uri"), mode,
    expiresAt: Number.isNaN(expiresAt) ? 0 : expiresAt,
  });
}

/**
 * Make one per process.
 *
 * ```ts
 * const keys = new TenantKeys({ api, app: "notes", service: "cache" });
 * const space = await keys.forTenant(principal);
 * // a client logged in with space.login (see credentials())
 * await redis.set(space.key("greeting"), "hello", { EX: 60 });
 * ```
 */
export class TenantKeys {
  private readonly service: string;
  private readonly now: () => number;
  private readonly warn: (message: string, err: unknown) => void;
  private readonly entries = new Map<string, Entry>();
  private readonly generation = new Map<string, number>();
  private readonly fetching = new Map<string, Promise<KeySpace>>();

  constructor(private readonly o: TenantKeysOptions) {
    this.service = o.service ?? "cache";
    this.now = o.now ?? Date.now;
    this.warn = o.onWarning ?? ((message, err) => console.warn(message, err));
  }

  /**
   * The key space of the principal's tenant (or of a tenant id, for background jobs).
   *
   * Throws {@link TenantNotReady}, {@link TenantSuspended} or {@link NoTenant} for a tenant that cannot be served.
   */
  async forTenant(who: Principal | string | null | undefined): Promise<KeySpace> {
    const tenant = tenantIdOf(who);
    const held = this.entries.get(tenant);
    if (held && this.now() < held.refreshAt) return held.space;
    let pending = this.fetching.get(tenant); // one request per tenant at a time
    if (!pending) {
      pending = this.refresh(tenant).finally(() => {
        if (this.fetching.get(tenant) === pending) this.fetching.delete(tenant);
      });
      this.fetching.set(tenant, pending);
    }
    return pending;
  }

  /**
   * A function that answers the tenant's user and password when asked, for a client library's credentials callback, so
   * that each new connection logs in with the current password. When the server answers `WRONGPASS`, call
   * {@link expire} with the refused password and connect again.
   */
  credentials(tenantId: string): () => Promise<{ username: string; password: string }> {
    return async () => {
      const { login } = await this.forTenant(tenantId);
      return { username: login.username, password: login.password };
    };
  }

  /** The server refused this password: ask maturad again before it is used for another connection. */
  expire(tenantId: string, password: string): void {
    const held = this.entries.get(tenantIdOf(tenantId));
    if (held && held.space.login.password === password) held.refreshAt = 0;
  }

  /** Forget what is cached for a tenant, so the next call asks maturad again. */
  invalidate(tenantId: string): void {
    const tenant = tenantIdOf(tenantId);
    this.entries.delete(tenant);
    this.generation.set(tenant, (this.generation.get(tenant) ?? 0) + 1);
    this.fetching.delete(tenant);
  }

  /**
   * Give every Matura event received (webhook or change feed) to this: a tenant's suspension, a binding change or the
   * app being disabled then takes effect at once in this process.
   */
  handleEvent(event: MaturaEvent): void {
    const data = event.data;
    const object = data?.object;
    if (object !== "tenant" && object !== "binding" && object !== "tenant_app") return;
    const payload = data?.[object] as { id?: unknown; tenant_id?: unknown } | undefined;
    const id = object === "tenant" ? payload?.id : payload?.tenant_id;
    if (typeof id !== "string") return;
    try {
      this.invalidate(id);
    } catch (err) {
      if (!(err instanceof TenantError)) throw err; // not a tenant id
    }
  }

  private async refresh(tenant: string): Promise<KeySpace> {
    for (let attempt = 0; attempt < 3; attempt++) {
      const generation = this.generation.get(tenant) ?? 0;
      let space: KeySpace;
      try {
        // no retries: credentials already held serve instead, and a request is waiting
        space = spaceOf(tenant, await withoutRetry(() => this.o.api.bindingCredentials(this.o.app, tenant, this.service)));
      } catch (err) {
        return this.failed(tenant, err);
      }
      if ((this.generation.get(tenant) ?? 0) !== generation) continue; // the answer may predate the change
      const now = this.now();
      const left = Math.min(Math.max(space.login.expiresAt - now, 0), STALE_MS);
      this.entries.set(tenant, { space, refreshAt: now + Math.min(this.o.maxAgeMs ?? 60_000, left), staleUntil: now + left });
      return space;
    }
    throw new TenantNotReady(tenant, "the organisation's binding is changing; try again");
  }

  /** What a failed refresh leaves: the credentials held, when the failure may pass, else the error. */
  private failed(tenant: string, err: unknown): KeySpace {
    const { refusal, passing } = classify(tenant, err);
    const held = this.entries.get(tenant);
    const now = this.now();
    if (passing && held && now < held.staleUntil) {
      held.refreshAt = Math.min(now + RETRY_MS, held.staleUntil);
      this.warn(`matura: cannot refresh the credentials of tenant ${tenant}, using those held`, err);
      return held.space;
    }
    this.entries.delete(tenant);
    throw refusal ?? err;
  }
}
