// SPDX-License-Identifier: Apache-2.0
/**
 * The app's own actions in the organisation's audit log (technical specification §13.5). `MaturaAPI.recordAudit` writes
 * events at once; {@link auditQueue} sends them beside the request.
 *
 * Name people with `for` and never in `id`, `summary` or `data`: once a person is erased, the audit log hides their name
 * and address only where they are a whole value, not inside a sentence.
 */

import { createHash, randomUUID } from "node:crypto";
import { setTimeout as delay } from "node:timers/promises";

import { MaturaAPIError, withoutRetry } from "./errors.js";

/** One action of the app. */
export interface AuditEvent {
  /** The app's own id for what happened. A queue makes one when there is none. */
  id?: string;
  /** One to four words joined by dots: `note.exported`. */
  name: string;
  /** What happened, in a sentence of at most 200 characters on one line. */
  summary?: string;
  /** The id of the member who did it or, with `agent`, for whom. */
  for?: string;
  /** The id of the agent or service account that did it. Without it and `for`, the app did it. */
  agent?: string;
  /** `refused`: the app refused what was asked (default `ok`). */
  outcome?: "ok" | "refused";
  /** When it happened (default: now). */
  time?: Date | string;
  /** Anything else, at most 4,096 bytes. */
  data?: Record<string, unknown>;
}

const MAX_BATCH = 50;
const MAX_WAITING = 1000;
const DROP_LOG_EVERY_MS = 60_000;

/**
 * The `Idempotency-Key` of a call. It is made from the tenant and the body: the same events sent again are recorded
 * once, and a corrected event is not taken for the one refused.
 */
export function auditKey(tenantId: string, body: unknown): string {
  return createHash("sha256").update(`${tenantId}\n${JSON.stringify(body)}`).digest("hex");
}

export interface AuditQueueOptions {
  /** How long an event waits for others of its organisation (default 10 s). */
  intervalMs?: number;
  /** The waits before a batch that could not be sent is tried again; the last one repeats (default 1, 5, 30, 60 s). */
  retryMs?: number[];
  /** How long `close` tries (default 5 s). */
  closeMs?: number;
  /** Takes what the queue has to say (default: `console`). */
  log?: { warn(message: string): void; error(message: string): void };
}

/** The events of one organisation. `batch` was sent and is sent again as it is until maturad answers. */
interface Lane {
  tenantId: string;
  waiting: AuditEvent[];
  batch: AuditEvent[];
  failures: number;
  timer?: ReturnType<typeof setTimeout> | undefined;
  running?: Promise<void> | undefined;
}

type Client = { recordAudit(app: string, tenantId: string, events: AuditEvent[]): Promise<number> };

/**
 * Sends audit events beside the caller, in batches of up to 50 for each organisation: after 10 seconds, or at once when
 * 50 wait. A batch that cannot be sent is tried again after 1, 5 and 30 seconds and then every minute. An event maturad
 * refuses is dropped, and its id and the reason are logged; the others of its batch are sent. At most 1,000 events wait,
 * in memory: a further one is dropped. Made by {@link auditQueue}.
 */
export class AuditQueue {
  private readonly lanes = new Map<string, Lane>();
  private size = 0;
  private lost = 0;
  private closed = false;
  private stopped = false;
  private logged = -Infinity;
  private readonly interval: number;
  private readonly retries: number[];
  private readonly closing: number;
  private readonly log: NonNullable<AuditQueueOptions["log"]>;

  constructor(private readonly client: Client, private readonly app: string, o: AuditQueueOptions = {}) {
    this.interval = o.intervalMs ?? 10_000;
    this.retries = o.retryMs?.length ? o.retryMs : [1_000, 5_000, 30_000, 60_000];
    this.closing = o.closeMs ?? 5_000;
    this.log = o.log ?? console;
  }

  /** How many events were not recorded: refused by maturad, or without room in the queue. */
  get dropped(): number {
    return this.lost;
  }

  /**
   * Put an event in the queue and return at once; it never throws. The event gets an id and the time when it has none,
   * and is copied. One that cannot be written as JSON is dropped and logged.
   */
  add(tenantId: string, event: AuditEvent): void {
    let copy: AuditEvent;
    try {
      if (!tenantId) throw new TypeError("a tenant id is required");
      copy = JSON.parse(JSON.stringify({ ...event, id: event.id ?? randomUUID(), time: event.time ?? new Date() })) as AuditEvent;
    } catch (err) {
      this.lost++;
      this.log.error(`matura: an audit event was dropped: ${String(err)}`);
      return;
    }
    if (this.closed || this.size >= MAX_WAITING) {
      this.lost++;
      if (performance.now() - this.logged >= DROP_LOG_EVERY_MS) {
        this.logged = performance.now();
        this.log.error(`matura: an audit event was dropped, as the queue is ${this.closed ? "closed" : "full"} (${this.lost} dropped so far)`);
      }
      return;
    }
    let lane = this.lanes.get(tenantId);
    if (!lane) this.lanes.set(tenantId, (lane = { tenantId, waiting: [], batch: [], failures: 0 }));
    lane.waiting.push(copy);
    this.size++;
    if (lane.waiting.length >= MAX_BATCH && !lane.failures) void this.start(lane);
    else if (!lane.timer && !lane.running) this.later(lane, this.interval);
  }

  /**
   * Send what waits now. Resolves when each batch was sent, was refused or could not be sent, with whether nothing is
   * left waiting; it never rejects.
   */
  async flush(): Promise<boolean> {
    await Promise.all([...this.lanes.values()].map(async (lane) => {
      await lane.running;
      if (lane.batch.length || lane.waiting.length) await this.start(lane);
    }));
    return this.size === 0;
  }

  /**
   * Send what waits, for at most 5 seconds. What could not be sent by then is lost, and logged. Events added from now on
   * are dropped.
   */
  async close(): Promise<void> {
    this.closed = true;
    const over = new AbortController();
    const send = async (): Promise<void> => {
      while (!(await this.flush()) && !over.signal.aborted) {
        await delay(this.retries[0]!, undefined, { signal: over.signal }).catch(() => undefined);
      }
    };
    await Promise.race([send(), delay(this.closing, undefined, { signal: over.signal }).catch(() => undefined)]);
    this.stopped = true;
    over.abort();
    for (const lane of this.lanes.values()) clearTimeout(lane.timer);
    this.lanes.clear();
    if (this.size) this.log.error(`matura: ${this.size} audit events could not be sent before the queue closed`);
    this.lost += this.size;
    this.size = 0;
  }

  private later(lane: Lane, ms: number): void {
    lane.timer = setTimeout(() => void this.start(lane), ms);
    lane.timer.unref(); // a queue does not keep the process running: close it to send what waits
  }

  private start(lane: Lane): Promise<void> {
    clearTimeout(lane.timer);
    lane.timer = undefined;
    return (lane.running ??= Promise.resolve().then(() => this.drain(lane))); // so that running is set before it ends
  }

  /** Sends what waited when it began, and what comes meanwhile only by whole batches. Never rejects. */
  private async drain(lane: Lane): Promise<void> {
    let left = lane.batch.length + lane.waiting.length;
    let pause: number | undefined;
    while (pause === undefined && !this.stopped
      && (lane.batch.length || (lane.waiting.length && (left > 0 || lane.waiting.length >= MAX_BATCH)))) {
      if (!lane.batch.length) lane.batch = lane.waiting.splice(0, MAX_BATCH);
      const before = lane.batch.length;
      let failure: unknown;
      try {
        await withoutRetry(() => this.client.recordAudit(this.app, lane.tenantId, lane.batch));
      } catch (err) {
        failure = err ?? new Error("failed");
      }
      if (this.stopped) return; // which counted what was left
      pause = this.settle(lane, failure);
      left -= before - lane.batch.length;
      this.size -= before - lane.batch.length;
    }
    lane.running = undefined;
    if (this.stopped) return;
    if (lane.batch.length || lane.waiting.length) this.later(lane, pause ?? this.interval);
    else this.lanes.delete(lane.tenantId);
  }

  /** Takes from the batch what the answer settled; how long to wait when it has to be sent again. */
  private settle(lane: Lane, failure: unknown): number | undefined {
    if (failure === undefined) {
      lane.batch = [];
    } else if (failure instanceof MaturaAPIError && !temporary(failure)) {
      const at = refusedEvent(failure, lane.batch.length);
      const out = at === undefined ? lane.batch : [lane.batch[at]!];
      lane.batch = at === undefined ? [] : lane.batch.filter((_, i) => i !== at);
      this.lost += out.length;
      this.log.error(`matura: maturad refused audit events of the organisation ${lane.tenantId}, which are dropped: ${
        failure.detail || failure.message} (ids ${JSON.stringify(out.map((e) => e.id))})`);
    } else {
      const asked = failure instanceof MaturaAPIError ? (failure.retryAfterSeconds ?? 0) * 1000 : 0;
      const pause = Math.max(this.retries[Math.min(lane.failures, this.retries.length - 1)]!, asked);
      if (++lane.failures === 1) {
        this.log.warn(`matura: ${lane.batch.length} audit events could not be sent and are tried again: ${String(failure)}`);
      }
      return pause;
    }
    lane.failures = 0;
    return undefined;
  }
}

/** A queue for the app's audit events: make one per process, and `await queue.close()` when the app stops. */
export function auditQueue(client: Client, app: string, options?: AuditQueueOptions): AuditQueue {
  return new AuditQueue(client, app, options);
}

/** The same batch may be taken later. */
function temporary(e: MaturaAPIError): boolean {
  return e.status >= 500 || [408, 425, 429].includes(e.status) || e.problem === "idempotency-in-flight";
}

/** The place in the batch of the one event maturad refused it for. */
function refusedEvent(e: MaturaAPIError, size: number): number | undefined {
  const at = e.status === 422 ? (e.body as { event?: unknown } | null | undefined)?.event : undefined;
  return typeof at === "number" && Number.isInteger(at) && at >= 0 && at < size ? at : undefined;
}
