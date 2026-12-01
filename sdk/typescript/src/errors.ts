// SPDX-License-Identifier: Apache-2.0
/**
 * Errors of calls to maturad, and when such a call is made again.
 *
 * Every API call that maturad answers with an error status throws {@link MaturaAPIError}. Test its `problem`
 * (`"tenant-suspended"`, `"rate-limited"`, …) rather than the text of `detail`.
 *
 * Calls that are safe to repeat are made again, 3 times by default, after 429, 502, 503 and 504 and after a connection
 * that failed: every GET and PUT, the POSTs that only read or that repeat harmlessly (credentials, data keys,
 * permission checks and relation writes, usage and quotas, which count each event id once), and the remaining POSTs
 * because they carry an `Idempotency-Key`, made anew for each call. The wait is the answer's `Retry-After`, or else a
 * short random and growing one; a call gives up rather than wait more than 30 seconds in all. A request that timed out
 * is not made again. `new MaturaAPI({ maxRetries: 0 })`, or {@link withoutRetry}, makes each request once.
 */

import { AsyncLocalStorage } from "node:async_hooks";
import { randomUUID } from "node:crypto";

/** The version of the SDK, sent to maturad as `User-Agent`. */
export const VERSION = "0.1.0";
export const USER_AGENT = `matura-sdk-typescript/${VERSION}`;

export const DEFAULT_RETRIES = 3;
/** The most one call waits between its attempts, in milliseconds, all waits together. */
export const MAX_RETRY_WAIT_MS = 30_000;
const BACKOFF_MS = 200;
const RETRY_STATUSES = [429, 502, 503, 504];

/** maturad answered with an error status (other than 410 on the change feed). */
export class MaturaAPIError extends Error {
  /** The problem document's `type` without its `urn:matura:problem:` prefix ({@link problemName}); `""` when there is none. */
  readonly problem: string;
  readonly detail: string;
  /** The seconds of the answer's `Retry-After`; undefined without one. */
  readonly retryAfterSeconds: number | undefined;

  constructor(readonly status: number, readonly body: unknown, message: string, retryAfterSeconds?: number) {
    super(message);
    this.name = "MaturaAPIError";
    const doc = (body && typeof body === "object" ? body : {}) as { type?: unknown; detail?: unknown };
    this.problem = problemName(doc.type);
    this.detail = typeof doc.detail === "string" ? doc.detail : "";
    this.retryAfterSeconds = retryAfterSeconds;
  }
}

/** Starts the type of every problem document maturad answers: `urn:matura:problem:<name>`. */
export const PROBLEM_TYPE_PREFIX = "urn:matura:problem:";

/**
 * The name in a problem document's `type`: what follows {@link PROBLEM_TYPE_PREFIX}. Of a type in the earlier form, an
 * https URI (`https://matura.dev/problems/<name>`, as earlier maturad releases answer), it is the last path segment, so
 * that this SDK reads the answers of both. `""` for `about:blank` and for no type.
 */
export function problemName(type: unknown): string {
  if (typeof type !== "string") return "";
  if (type.startsWith(PROBLEM_TYPE_PREFIX)) return type.slice(PROBLEM_TYPE_PREFIX.length);
  if (type === "about:blank") return "";
  return type.replace(/\/+$/, "").split("/").pop() ?? "";
}

/** The seconds a `Retry-After` header asks for (it holds a number of seconds or a date). */
export function retryAfterSeconds(value: string | null, now = Date.now()): number | undefined {
  const v = value?.trim();
  if (!v) return undefined;
  if (/^\d+$/.test(v)) return Number(v);
  // an HTTP date ends with GMT; Date.parse alone would read all sorts of things
  const at = v.endsWith("GMT") ? Date.parse(v) : Number.NaN;
  return Number.isNaN(at) ? undefined : Math.max((at - now) / 1000, 0);
}

const off = new AsyncLocalStorage<true>();

/**
 * The calls `fn` makes are made once: for a caller that has an answer of its own for a maturad it cannot reach, and no
 * time to wait.
 */
export function withoutRetry<T>(fn: () => T): T {
  return off.run(true, fn);
}

/** One answer of maturad, read. */
export interface Answer {
  status: number;
  ok: boolean;
  retryAfter: string | null;
  text: string;
  json: unknown;
}

export interface RetryOptions {
  method: string;
  /** A POST that may be repeated as it is, without an `Idempotency-Key`. */
  safe: boolean;
  retries: number;
  sleep: (ms: number) => Promise<unknown>;
}

/** Make a call through `attempt` (given the headers to add), again as described above; returns the last answer. */
export async function withRetry(o: RetryOptions, attempt: (headers: Record<string, string>) => Promise<Answer>): Promise<Answer> {
  const headers: Record<string, string> = { "user-agent": USER_AGENT };
  const keyed = o.method === "POST" && !o.safe;
  if (keyed) headers["idempotency-key"] = randomUUID();
  const retries = off.getStore() ? 0 : o.retries;
  let waited = 0;
  for (let made = 0; ; made++) {
    let answer: Answer | undefined;
    let failure: unknown;
    try {
      answer = await attempt({ ...headers });
    } catch (err) {
      // fetch throws TypeError for a connection that failed or broke; a timeout (TimeoutError) is not among them:
      // repeating one multiplies the wait
      if ((err as { name?: unknown } | null)?.name !== "TypeError") throw err;
      failure = err;
    }
    let asked: number | undefined;
    if (answer) {
      // 409 idempotency-in-flight: an earlier attempt of this very call is still running
      const running = keyed && answer.status === 409
        && problemName((answer.json as { type?: unknown } | null | undefined)?.type) === "idempotency-in-flight";
      if (!RETRY_STATUSES.includes(answer.status) && !running) return answer;
      asked = retryAfterSeconds(answer.retryAfter);
    }
    const pause = asked !== undefined ? asked * 1000 : BACKOFF_MS * 2 ** made * (0.5 + Math.random() / 2);
    if (made >= retries || waited + pause > MAX_RETRY_WAIT_MS) {
      if (answer) return answer;
      throw failure;
    }
    waited += pause;
    await o.sleep(pause);
  }
}
