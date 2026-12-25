// SPDX-License-Identifier: Apache-2.0
/** The app's own actions in the audit log: `MaturaAPI.recordAudit` and `auditQueue`. */
import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { setTimeout as delay } from "node:timers/promises";

import { MaturaAPI, MaturaAPIError, auditQueue, type AuditEvent } from "../src/index.js";

type Reply = { status: number; headers?: Record<string, string>; body?: unknown } | Error;
interface Seen { path: string; key: string | null; body: string }

/** Records what it is sent; answers from `replies` first, then 200. */
function maturad(...replies: Reply[]) {
  const state = { replies, seen: [] as Seen[], hold: undefined as Promise<void> | undefined, said: [] as string[] };
  const api = new MaturaAPI({
    baseUrl: "http://maturad", clientId: "notes", clientSecret: "s",
    fetch: (async (url: URL, init: RequestInit) => {
      await state.hold;
      state.seen.push({ path: url.pathname, key: new Headers(init.headers).get("idempotency-key"), body: String(init.body) });
      const reply = state.replies.shift() ?? { status: 200, body: { recorded: 1 } };
      if (reply instanceof Error) throw reply;
      return new Response(JSON.stringify(reply.body ?? {}), { status: reply.status, headers: reply.headers });
    }) as typeof fetch,
  });
  const say = (message: string) => void state.said.push(message);
  const queue = (more = {}) => auditQueue(api, "notes",
    { intervalMs: 50, retryMs: [20, 50], closeMs: 300, log: { warn: say, error: say }, ...more });
  const ids = () => state.seen.map((r) => (JSON.parse(r.body) as { events: AuditEvent[] }).events.map((e) => e.id));
  const until = async (n: number) => {
    for (let i = 0; i < 1000 && state.seen.length < n; i++) await delay(5);
    assert.equal(state.seen.length, n);
  };
  return { state, api, queue, ids, until };
}

describe("recordAudit", () => {
  it("sends the events and a key of their own", async () => {
    const { state, api } = maturad();
    const events: AuditEvent[] = [
      { id: "run-1", name: "note.exported", summary: "Exported", for: "ana", agent: "bot", outcome: "refused", time: new Date("2026-12-25T10:00:00Z"), data: { n: 12 } },
      { id: "run-2", name: "note.read" },
    ];
    assert.equal(await api.recordAudit("notes", "t1", events), 1);
    await api.recordAudit("notes", "t1", events);
    await api.recordAudit("notes", "t2", events); // the keys are the app's, for all its organisations
    await api.recordAudit("notes", "t1", events.slice(1));
    const [first, again, elsewhere, fewer] = state.seen as [Seen, Seen, Seen, Seen];
    assert.equal(first.path, "/v1/apps/notes/tenants/t1/audit");
    assert.deepEqual(JSON.parse(first.body), { events: [
      { id: "run-1", name: "note.exported", summary: "Exported", for: "ana", agent: "bot", outcome: "refused", time: "2026-12-25T10:00:00.000Z", data: { n: 12 } },
      { id: "run-2", name: "note.read" }] });
    assert.match(first.key!, /^[0-9a-f]{64}$/);
    assert.equal(again.key, first.key);
    assert.equal(new Set([first.key, elsewhere.key, fewer.key]).size, 3);
    state.replies.push({ status: 422, body: { type: "urn:matura:problem:invalid" } });
    await assert.rejects(api.recordAudit("notes", "t1", events), (e: unknown) => e instanceof MaturaAPIError && e.problem === "invalid");
  });
});

describe("auditQueue", () => {
  it("returns at once and sends batches of 50", async () => {
    const { state, queue, ids, until } = maturad();
    let release!: () => void;
    state.hold = new Promise((resolve) => (release = resolve));
    const q = queue();
    const data = { n: 1 };
    for (let i = 0; i < 60; i++) q.add("t1", { id: String(i), name: "note.read", data });
    data.n = 2;
    q.add("t2", { name: "note.read" });
    assert.equal(state.seen.length, 0);
    release();
    await until(3);
    await q.close();
    assert.equal(q.dropped, 0);
    assert.deepEqual(ids().map((b) => b.length).sort(), [1, 10, 50]);
    assert.deepEqual(ids().filter((_, i) => state.seen[i]!.path.includes("/t1/")).flat(), Array.from({ length: 60 }, (_, i) => String(i)));
    assert.ok(state.seen.every((r) => !r.body.includes('"n":2'))); // as it was when it was added
    const alone = (JSON.parse(state.seen.find((r) => r.path.includes("/t2/"))!.body) as { events: AuditEvent[] }).events[0]!;
    assert.ok(alone.id && alone.time);
  });

  it("sends a batch again unchanged", async () => {
    const { state, queue, ids, until } = maturad({ status: 503 }, new TypeError("fetch failed"),
      new DOMException("too slow", "TimeoutError") as Error, { status: 429, headers: { "retry-after": "0" } },
      { status: 409, body: { type: "urn:matura:problem:idempotency-in-flight" } }, { status: 500 });
    const q = queue();
    q.add("t1", { id: "1", name: "a" });
    await until(1);
    q.add("t1", { id: "2", name: "a" }); // goes with the next batch
    await until(8);
    assert.deepEqual(ids(), [...Array.from({ length: 7 }, () => ["1"]), ["2"]]);
    for (const r of state.seen.slice(0, 7)) assert.deepEqual(r, state.seen[0]);
    assert.notEqual(state.seen[7]!.key, state.seen[0]!.key);
    assert.equal(await q.flush(), true);
    assert.equal(q.dropped, 0);
  });

  it("drops the event that is refused and sends the others", async () => {
    const { state, queue, ids } = maturad({ status: 422, body: { detail: "events[1].summary must be on one line", event: 1 } });
    const q = queue();
    for (let i = 0; i < 3; i++) q.add("t1", { id: `id-${i}`, name: "a" });
    assert.equal(await q.flush(), true);
    assert.deepEqual(ids(), [["id-0", "id-1", "id-2"], ["id-0", "id-2"]]);
    assert.equal(q.dropped, 1);
    assert.equal(state.said.length, 1);
    assert.match(state.said[0]!, /one line.*id-1/);
    // an answer that names no event is about the whole batch
    state.replies.push({ status: 409, body: { type: "urn:matura:problem:tenant-suspended" } });
    q.add("t1", { id: "4", name: "a" });
    q.add("t1", { id: "5", name: "a" });
    assert.equal(await q.flush(), true);
    assert.equal(q.dropped, 3);
    // what cannot be written as JSON never throws at the caller
    q.add("t1", { name: "a", data: { n: 1n } });
    q.add("", { name: "a" });
    assert.equal(q.dropped, 5);
    assert.equal(state.seen.length, 3);
  });

  it("does not grow without end", async () => {
    const { state, queue, ids } = maturad(...Array.from({ length: 1000 }, () => ({ status: 503 })));
    const q = queue({ intervalMs: 3_600_000, retryMs: [3_600_000] });
    for (let i = 0; i < 1005; i++) q.add("t1", { id: String(i), name: "a" });
    assert.equal(q.dropped, 5);
    assert.equal(state.said.filter((s) => s.includes("the queue is full")).length, 1);
    assert.equal(await q.flush(), false);
    state.replies.length = state.seen.length = 0;
    assert.equal(await q.flush(), true);
    assert.equal(state.seen.length, 20);
    assert.deepEqual(ids().flat(), Array.from({ length: 1000 }, (_, i) => String(i)));
  });

  it("sends what waits when it is closed, and gives up in time", async () => {
    const { state, queue, ids } = maturad({ status: 503 });
    const q = queue();
    q.add("t1", { id: "1", name: "a" });
    await q.close();
    assert.deepEqual(ids(), [["1"], ["1"]]);
    assert.equal(q.dropped, 0);
    q.add("t1", { id: "2", name: "a" });
    assert.equal(q.dropped, 1);
    assert.equal(state.seen.length, 2);

    const stuck = maturad();
    stuck.state.hold = new Promise(() => undefined); // maturad does not answer
    const q2 = stuck.queue();
    q2.add("t1", { id: "1", name: "a" });
    const begin = Date.now();
    await q2.close();
    assert.ok(Date.now() - begin < 3_000);
    assert.equal(q2.dropped, 1);
  });
});
