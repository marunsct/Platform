// SPDX-License-Identifier: Apache-2.0
/**
 * What maturad answered for each tenant, for the routers of the SDK (`TenantClients`, `TenantKeys`): credentials are
 * renewed beside the callers, one fetch per tenant at a time, and a refusal is remembered for a moment. The Go and
 * Python SDKs keep the same times.
 */

/** The pause after a refresh that failed because maturad could not be reached. */
const RETRY_MS = 5_000;
/** The longest a refusal answers without asking maturad again. */
const REMEMBERED_MS = 5_000;
/** How long a value is used at most while maturad cannot be reached. */
const LIMIT_MS = 3_600_000;
/**
 * How long a caller waits for the refresh of a value older than `maxAgeMs` but still valid: a maturad that has not
 * answered by then counts as one that cannot be reached.
 */
const PATIENCE_MS = 1_000;
/** Bounds one fetch, which no caller's signal does. */
const FETCH_MS = 10_000;
/** How many remembered refusals there are before the expired ones are cleared out. */
const SWEPT = 1_000;

export interface HeldOptions<T> {
  maxAgeMs: number;
  /** Milliseconds since the epoch. */
  now: () => number;
  /** Asks maturad; `expiresAt` is when the value stops being valid. */
  fetch: (tenant: string) => Promise<{ value: T; expiresAt: number }>;
  /**
   * What a failed fetch means: the error callers get, whether it may pass (a value held is then still used), and for
   * how long to remember one that does not pass (at most, and by default, 5 s).
   */
  judge: (tenant: string, err: unknown) => { answer: unknown; passing: boolean; rememberMs?: number };
  /** The error for a tenant that was forgotten each time it was fetched. */
  changing: (tenant: string) => Error;
  /** Told of each tenant whose value was dropped because maturad refused it. */
  refused?: (tenant: string) => void;
  /** Told of a refresh that failed while the value held is still used. */
  kept: (tenant: string, err: unknown) => void;
}

interface Entry<T> {
  value: T;
  refreshAt: number; // renew beside the callers after this
  waitAt: number; // callers wait for the renewal after this
  validUntil: number;
}

/**
 * One value for each tenant.
 *
 * A value is given at once until it is `maxAgeMs` old, and from three quarters of that on it is renewed beside the
 * callers. So a tenant in steady use never waits, and what maturad decided meanwhile (a suspension) holds within
 * `maxAgeMs`. An older one waits for its renewal, and is given only when maturad cannot be reached, until it expires or
 * is an hour old.
 */
export class HeldCache<T> {
  private readonly entries = new Map<string, Entry<T>>();
  private readonly refusals = new Map<string, { err: unknown; until: number }>();
  private readonly generation = new Map<string, number>();
  private readonly flights = new Map<string, Promise<T>>();

  constructor(private readonly o: HeldOptions<T>) {}

  /** The tenant's value; rejects with why there is none. */
  async get(tenant: string): Promise<T> {
    const now = this.o.now();
    const refusal = this.refusals.get(tenant);
    if (refusal && now < refusal.until) throw refusal.err;
    const held = this.entries.get(tenant);
    const valid = held !== undefined && now < held.validUntil;
    if (valid && now < held.refreshAt) return held.value;
    let flight = this.flights.get(tenant);
    if (!flight) {
      flight = this.fly(tenant);
      flight.catch(() => {}); // every caller may have gone
      this.flights.set(tenant, flight);
    }
    if (!valid) return flight;
    if (now < held.waitAt) return held.value;
    let timer: NodeJS.Timeout | undefined;
    const enough = new Promise<true>((resolve) => {
      timer = setTimeout(() => resolve(true), PATIENCE_MS);
    });
    try {
      if ((await Promise.race([flight.then(() => false), enough])) && this.entries.get(tenant) === held) {
        held.waitAt = this.o.now() + RETRY_MS;
        return held.value;
      }
    } finally {
      clearTimeout(timer);
    }
    return flight; // it has settled, or the value was forgotten meanwhile
  }

  /** Fetch until the answer does not predate a {@link forget}. */
  private async fly(tenant: string): Promise<T> {
    await undefined; // the flight is in the map before it can end
    for (let attempt = 0; attempt < 3; attempt++) {
      const generation = this.generation.get(tenant) ?? 0;
      let outcome: () => T;
      try {
        const { value, expiresAt } = await this.fetch(tenant);
        outcome = () => this.settled(tenant, value, expiresAt);
      } catch (err) {
        outcome = () => this.failed(tenant, err);
      }
      if ((this.generation.get(tenant) ?? 0) !== generation) continue;
      this.flights.delete(tenant);
      return outcome();
    }
    this.flights.delete(tenant);
    throw this.o.changing(tenant);
  }

  private async fetch(tenant: string): Promise<{ value: T; expiresAt: number }> {
    let timer: NodeJS.Timeout | undefined;
    try {
      return await Promise.race([this.o.fetch(tenant), new Promise<never>((_, reject) => {
        timer = setTimeout(() => reject(new DOMException("maturad did not answer in time", "TimeoutError")), FETCH_MS);
      })]);
    } finally {
      clearTimeout(timer);
    }
  }

  private settled(tenant: string, value: T, expiresAt: number): T {
    const now = this.o.now();
    const left = Math.max(expiresAt - now, 0);
    const age = Math.min(this.o.maxAgeMs, left);
    this.entries.set(tenant, { value, refreshAt: now + age * 3 / 4, waitAt: now + age,
      validUntil: now + Math.min(left, LIMIT_MS) });
    this.refusals.delete(tenant);
    return value;
  }

  /** What a failed fetch leaves: the value held, when the failure may pass, else the error. */
  private failed(tenant: string, err: unknown): T {
    const now = this.o.now();
    const { answer, passing, rememberMs } = this.o.judge(tenant, err);
    const held = this.entries.get(tenant);
    if (passing && held && now < held.validUntil) {
      held.refreshAt = now + RETRY_MS;
      held.waitAt = held.validUntil;
      this.o.kept(tenant, err);
      return held.value;
    }
    this.entries.delete(tenant);
    if (!passing) {
      if (this.refusals.size >= SWEPT) {
        for (const [t, r] of this.refusals) if (now >= r.until) this.refusals.delete(t);
      }
      this.refusals.set(tenant, { err: answer, until: now + Math.min(rememberMs || REMEMBERED_MS, REMEMBERED_MS) });
      this.o.refused?.(tenant);
    }
    throw answer;
  }

  /**
   * Drop what is held of a tenant, a refusal included: the next {@link get} asks maturad, and an answer under way that
   * may predate this is not used.
   */
  forget(tenant: string): void {
    this.entries.delete(tenant);
    this.refusals.delete(tenant);
    this.generation.set(tenant, (this.generation.get(tenant) ?? 0) + 1);
  }

  /** Have the tenant's value asked for again before it is used, when it is one that `match` recognises. */
  expire(tenant: string, match: (value: T) => boolean): void {
    const held = this.entries.get(tenant);
    if (held && match(held.value)) held.refreshAt = held.waitAt = 0;
  }
}
