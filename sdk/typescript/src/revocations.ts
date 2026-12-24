// SPDX-License-Identifier: Apache-2.0
/** Instant revocation (technical specification §21): refuse tokens Matura revoked before they expire. */

import { setTimeout as delay } from "node:timers/promises";

import { withoutRetry } from "./errors.js";

/**
 * How long a revocation matters at least: the longest token lifetime plus skew, with margin (seconds). An installation
 * that accepts longer tokens says so when the set is loaded, and the set then keeps them longer.
 */
export const REVOCATION_WINDOW_SECONDS = 15 * 60;

/**
 * How far the clock that sets a token's `iat` may be ahead of the one that sets `not_before` (seconds); maturad allows the
 * same.
 */
export const REVOCATION_SKEW_SECONDS = 5;

export interface Revocation {
  id: string;
  user_id: string;
  /** Only tokens this agent got for `user_id` (a consent withdrawn). */
  actor_id?: string | null;
  tenant_id?: string | null;
  session_id?: string | null;
  /** RFC 3339 time: tokens issued up to 5 seconds after it are revoked. */
  not_before: string;
  reason?: string;
}

function seconds(t: string): number {
  return Date.parse(t) / 1000;
}

/**
 * Whether a revocation stops a token with these claims: `sub` (or `act.sub`) is its user, `tid` its tenant when it
 * names one, `sid` its session when it names one, and `iat` is at most 5 seconds after `not_before`. A token without `iat` counts
 * as issued before it.
 */
export function covers(r: Revocation, claims: Record<string, unknown>): boolean {
  const act = claims["act"];
  const actSub = act && typeof act === "object" ? (act as Record<string, unknown>)["sub"] : undefined;
  if (r.actor_id) {
    if (r.user_id !== claims["sub"] || actSub !== r.actor_id) return false;
  } else if (r.user_id !== claims["sub"] && r.user_id !== actSub) return false;
  if (r.tenant_id && r.tenant_id !== claims["tid"]) return false;
  if (r.session_id && r.session_id !== claims["sid"]) return false;
  const iat = claims["iat"];
  return typeof iat !== "number" || iat <= seconds(r.not_before) + REVOCATION_SKEW_SECONDS;
}

/**
 * Recent revocations a {@link Verifier} consults (`new Verifier({ …, revocations })`). Fill it at start with `load`
 * and keep it current with `apply` (the webhook handler and {@link Sync} call it when given `revocations`) or, without
 * webhooks, with `poll`. The set is per process and fail-open: a process that has not heard of a revocation accepts the
 * token until it expires (contract §2.2).
 */
export class Revocations {
  private readonly byId = new Map<string, Revocation>();
  private readonly clock: () => number;
  private window = REVOCATION_WINDOW_SECONDS;

  constructor(opts: { now?: () => number } = {}) {
    this.clock = opts.now ?? (() => Date.now() / 1000);
  }

  add(...revocations: Revocation[]): void {
    const cutoff = this.clock() - this.window;
    for (const [id, r] of this.byId) if (seconds(r.not_before) < cutoff) this.byId.delete(id);
    for (const r of revocations) {
      if (r && r.id && r.user_id && seconds(r.not_before) >= cutoff) this.byId.set(r.id, r);
    }
  }

  /** Add the revocation a `matura.revocation.created` event carries; other events are ignored. */
  apply(event: Record<string, unknown>): boolean {
    if (event["type"] !== "matura.revocation.created") return false;
    const data = event["data"];
    const r = data && typeof data === "object" ? (data as Record<string, unknown>)["revocation"] : undefined;
    if (!r || typeof r !== "object") return false;
    this.add(r as Revocation);
    return true;
  }

  revoked(claims: Record<string, unknown>): boolean {
    for (const r of this.byId.values()) if (covers(r, claims)) return true;
    return false;
  }

  get size(): number {
    return this.byId.size;
  }

  /**
   * Fetch the app's recent revocations (`GET /v1/apps/{app}/revocations`). The set keeps revocations as long as the
   * answer's `window_seconds` says, never less than {@link REVOCATION_WINDOW_SECONDS}.
   */
  async load(api: RevocationSource, app: string): Promise<void> {
    const page = await api.revocations(app);
    this.window = Math.max(REVOCATION_WINDOW_SECONDS, Number(page.window_seconds) || 0);
    this.add(...(page.items ?? []));
  }

  /**
   * Call `load` now and every `intervalMs` (default 5000) until `signal` aborts, which resolves the promise (for apps
   * without webhooks). A failed load keeps what is held and goes to `onError` when set; the next one tries again.
   */
  async poll(
    api: RevocationSource,
    app: string,
    opts: PollOptions = {},
  ): Promise<void> {
    const interval = opts.intervalMs && opts.intervalMs > 0 ? opts.intervalMs : 5000;
    const { signal, onError } = opts;
    while (!signal?.aborted) {
      try {
        await withoutRetry(() => this.load(api, app)); // the next round is the retry
      } catch (err) {
        if (!signal?.aborted) onError?.(err);
      }
      try {
        await delay(interval, undefined, signal ? { signal } : {});
      } catch {
        return; // aborted
      }
    }
  }
}

/** A {@link MaturaAPI}. */
export interface RevocationSource {
  revocations(app: string): Promise<{ items: Revocation[]; window_seconds?: number }>;
}

export interface PollOptions {
  /** Time between loads in milliseconds (default 5000). */
  intervalMs?: number;
  /** Aborting it ends the polling. */
  signal?: AbortSignal;
  onError?: (err: unknown) => void;
}
