// SPDX-License-Identifier: Apache-2.0
/**
 * Plan entitlements, usage and quotas (technical specification §22). The calls are `MaturaAPI.entitlements`,
 * `recordUsage` and `consumeQuota`; {@link EntitlementCache} makes a feature check cost nothing on most requests.
 */

import { withoutRetry } from "./errors.js";

/** One meter's use in its current period. */
export interface MeterUsage {
  /** `<app>.<name>`. */
  meter: string;
  /** `month`, `day` or `total`. */
  period: string;
  period_start: string;
  used: number;
  /** null: unlimited. */
  limit: number | null;
  hard: boolean;
}

/** A tenant's plan, features and this app's meters. `version` changes when the plan or its overrides do. */
export interface TenantEntitlements {
  tenant_id: string;
  plan?: { id: string; name: string } | null;
  features: Record<string, boolean>;
  meters: MeterUsage[];
  version: number;
}

/** Whether the tenant's plan turns a feature on. */
export function hasFeature(entitlements: TenantEntitlements | null | undefined, feature: string): boolean {
  return entitlements?.features?.[feature] === true;
}

/** Usage to report or to consume. */
export interface Usage {
  /** Makes a retry count once: name the work, say a run or job id. */
  id: string;
  /** The app's own name of the meter (`runs`). */
  meter: string;
  quantity: number;
  /** When it happened (default: now). */
  time?: Date | string;
}

/** The answer to a quota consume. */
export interface Quota {
  allowed: boolean;
  meter: string;
  used: number;
  limit: number | null;
  remaining: number | null;
  period: string;
  /** This id was consumed before. */
  duplicate: boolean;
}

export function usageBody(u: Usage): Record<string, unknown> {
  const body: Record<string, unknown> = { id: u.id, meter: u.meter, quantity: u.quantity };
  if (u.time !== undefined) body["time"] = u.time instanceof Date ? u.time.toISOString() : u.time;
  return body;
}

export interface EntitlementCacheOptions {
  /** A {@link MaturaAPI}. */
  api: { entitlements(app: string, tenantId: string): Promise<TenantEntitlements> };
  /** The app's slug. */
  app: string;
  /** How long entitlements count as fresh (default 30 s). */
  ttlMs?: number;
  /** Tenants held; the one asked for longest ago makes room (default 10,000). */
  maxTenants?: number;
  /** Milliseconds since the epoch, for tests. */
  now?: () => number;
}

/** The longest pause after a failed fetch (the TTL when that is shorter). */
const BACKOFF_MS = 5_000;

interface Entry {
  value?: TenantEntitlements;
  at: number;
  failure?: { error: unknown; at: number };
  pending?: Promise<void>;
}

/**
 * Keeps each tenant's entitlements for the TTL. Older ones are returned at once and refreshed beside the caller, one
 * fetch per tenant at a time, so only a tenant the cache does not hold waits for maturad. While maturad cannot be
 * reached the older entry is returned (see {@link lastError}) and the next fetch is not made for 5 seconds (the TTL
 * when shorter). Make one per process.
 *
 * ```ts
 * const features = new EntitlementCache({ api, app: "notes" });
 * if (await features.has(principal.tenantId!, "export")) …
 * ```
 */
export class EntitlementCache {
  private readonly entries = new Map<string, Entry>(); // the tenant asked for last is at the end
  private readonly ttl: number;
  private readonly max: number;
  private readonly now: () => number;

  constructor(private readonly o: EntitlementCacheOptions) {
    this.ttl = o.ttlMs && o.ttlMs > 0 ? o.ttlMs : 30_000;
    this.max = o.maxTenants && o.maxTenants > 0 ? o.maxTenants : 10_000;
    this.now = o.now ?? Date.now;
  }

  /** The tenant's entitlements; rejects with why they cannot be fetched only for a tenant never seen. */
  async get(tenantId: string): Promise<TenantEntitlements> {
    const entry = this.entry(tenantId);
    const due = entry.failure
      ? this.now() - entry.failure.at >= Math.min(this.ttl, BACKOFF_MS)
      : !entry.value || this.now() - entry.at >= this.ttl;
    if (due) entry.pending ??= this.fetch(tenantId, entry);
    if (!entry.value && entry.pending) await entry.pending;
    if (entry.value) return entry.value;
    throw entry.failure!.error;
  }

  /** Checks a feature through the cache (false when unknown). */
  async has(tenantId: string, feature: string): Promise<boolean> {
    try {
      return hasFeature(await this.get(tenantId), feature);
    } catch {
      return false;
    }
  }

  /** Why the tenant's entitlements could not be refreshed, while the cache answers with older ones. */
  lastError(tenantId: string): unknown {
    return this.entries.get(tenantId)?.failure?.error;
  }

  /**
   * Drop a tenant's cached entitlements (on `matura.tenant.updated`, a plan change): the next `get` fetches them again,
   * and waits.
   */
  forget(tenantId: string): void {
    this.entries.delete(tenantId);
  }

  private entry(tenantId: string): Entry {
    let entry = this.entries.get(tenantId);
    if (entry) {
      this.entries.delete(tenantId);
    } else {
      while (this.entries.size >= this.max) this.entries.delete(this.entries.keys().next().value!);
      entry = { at: 0 };
    }
    this.entries.set(tenantId, entry);
    return entry;
  }

  /** Never rejects: how it ended is in the entry. An entry forgotten meanwhile is no longer read. */
  private async fetch(tenantId: string, entry: Entry): Promise<void> {
    await Promise.resolve(); // so that entry.pending is set before this can clear it
    try {
      entry.value = await withoutRetry(() => this.o.api.entitlements(this.o.app, tenantId));
      entry.at = this.now();
      delete entry.failure;
    } catch (error) {
      entry.failure = { error, at: this.now() };
    } finally {
      delete entry.pending;
    }
  }
}
