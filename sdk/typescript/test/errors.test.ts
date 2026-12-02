// SPDX-License-Identifier: Apache-2.0
/** Typed errors, retries, Idempotency-Key and User-Agent of the API client (`errors.ts`). */
import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { retryAfterSeconds } from "../src/errors.js";
import { MaturaAPI, MaturaAPIError, VERSION, withoutRetry, type MaturaAPIOptions } from "../src/index.js";
import { repoFile } from "./helpers.js";

type Answer = [number, unknown, Record<string, string>?] | Error;

/** A client whose calls get the answers in turn (an Error is thrown); the last one repeats. */
function answering(answers: Answer[], options: Partial<MaturaAPIOptions> = {}) {
  const seen: Headers[] = [];
  const waits: number[] = [];
  const api = new MaturaAPI({
    baseUrl: "http://maturad", clientId: "notes", clientSecret: "s",
    sleep: async (ms) => void waits.push(ms),
    fetch: async (_url, init) => {
      seen.push(new Headers(init!.headers));
      const a = answers[Math.min(seen.length, answers.length) - 1]!;
      if (a instanceof Error) throw a;
      return new Response(JSON.stringify(a[1]), { status: a[0], headers: a[2] ?? {} });
    },
    ...options,
  });
  return { api, seen, waits };
}

const OK: Answer = [200, { state: "ready" }];
const busy = (after: string): Answer => [429, { type: "urn:matura:problem:rate-limited" }, { "retry-after": after }];

describe("retries", () => {
  it("makes a rate-limited call succeed on the second try", async () => {
    const { api, seen, waits } = answering([busy("1"), OK]);
    assert.equal((await api.placement("notes", "t1")).state, "ready");
    assert.deepEqual([seen.length, waits], [2, [1000]]);
    assert.equal(seen[0]!.get("user-agent"), `matura-sdk-typescript/${VERSION}`);
    assert.equal(seen[0]!.get("idempotency-key"), null);
  });

  it("does not ask again about a suspended tenant", async () => {
    const { api, seen } = answering([[409, { type: "urn:matura:problem:tenant-suspended", detail: "no" }]]);
    await assert.rejects(api.credentials("notes", "t1"), (err: unknown) => {
      assert.ok(err instanceof MaturaAPIError);
      assert.deepEqual([err.status, err.problem, err.detail], [409, "tenant-suspended", "no"]);
      return true;
    });
    assert.equal(seen.length, 1);
  });

  it("tries three more times, waiting longer each time", async () => {
    const { api, seen, waits } = answering([[503, {}]]);
    await assert.rejects(api.placement("notes", "t1"), MaturaAPIError);
    assert.equal(seen.length, 4);
    waits.forEach((w, i) => assert.ok(w >= 100 * 2 ** i && w <= 200 * 2 ** i, `${w}`));
  });

  it("keeps one Idempotency-Key for each call", async () => {
    const { api, seen } = answering([[502, {}], [504, {}], OK, OK]);
    await api.placementReady("notes", "t1");
    await api.placementReady("notes", "t1");
    const keys = seen.map((h) => h.get("idempotency-key"));
    assert.ok(keys[0] && keys[0] === keys[1] && keys[1] === keys[2] && keys[3] && keys[3] !== keys[0], keys.join(" "));
  });

  it("waits for an earlier attempt that is still running", async () => {
    const running: Answer = [409, { type: "urn:matura:problem:idempotency-in-flight" }, { "retry-after": "5" }];
    const { api, waits } = answering([running, OK]);
    await api.placementReady("notes", "t1");
    assert.deepEqual(waits, [5000]);
  });

  it("sends no key on a POST that repeats harmlessly", async () => {
    const { api, seen } = answering([[503, {}], [200, { allowed: true }]]);
    assert.equal(await api.check("notes", "t1", "user:1", "viewer", "doc:1"), true);
    assert.deepEqual(seen.map((h) => h.get("idempotency-key")), [null, null]);
  });

  it("retries a failed connection, not a timeout", async () => {
    const broken = new TypeError("fetch failed");
    const first = answering([broken, broken, OK]);
    await first.api.placement("notes", "t1");
    assert.equal(first.seen.length, 3);
    const second = answering([new DOMException("too slow", "TimeoutError")]);
    await assert.rejects(second.api.placement("notes", "t1"), { name: "TimeoutError" });
    assert.equal(second.seen.length, 1);
    const third = answering([broken]);
    await assert.rejects(third.api.placement("notes", "t1"), TypeError);
    assert.equal(third.seen.length, 4);
  });

  it("can be turned off", async () => {
    const off = answering([busy("1")], { maxRetries: 0 });
    await assert.rejects(off.api.placement("notes", "t1"), MaturaAPIError);
    const on = answering([busy("1")]);
    await assert.rejects(withoutRetry(() => on.api.placement("notes", "t1")), MaturaAPIError);
    assert.deepEqual([off.seen.length, on.seen.length, on.waits], [1, 1, []]);
  });

  it("gives a long Retry-After to the caller", async () => {
    const long = answering([busy("31")]);
    await assert.rejects(long.api.placement("notes", "t1"), { retryAfterSeconds: 31 });
    assert.equal(long.seen.length, 1);
    const twice = answering([busy("20")]); // all waits together are bounded too
    await assert.rejects(twice.api.placement("notes", "t1"), MaturaAPIError);
    assert.equal(twice.seen.length, 2);
  });

  it("reads a Retry-After date", () => {
    const now = Date.UTC(2026, 0, 1);
    assert.equal(retryAfterSeconds(new Date(now + 20_000).toUTCString(), now), 20);
    assert.equal(retryAfterSeconds("Mon, 01 Jan 2001 00:00:00 GMT", now), 0);
    assert.equal(retryAfterSeconds("2026", 0), 2026);
    assert.equal(retryAfterSeconds("soon", now), undefined);
  });

  it("names the package's version", () => {
    assert.equal(VERSION, JSON.parse(repoFile("sdk/typescript/package.json")).version);
  });
});
