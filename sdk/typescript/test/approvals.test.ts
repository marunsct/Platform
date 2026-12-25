// SPDX-License-Identifier: Apache-2.0
/** A person's approval of what an agent wants to do: `MaturaAPI.requestApproval` and `approved`. */
import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { setTimeout as delay } from "node:timers/promises";

import { MaturaAPI, MaturaAPIError, withoutRetry } from "../src/index.js";

type Read = string | number | Error;

/** Answers a read with the next of `reads` (the last one repeats; a number is a status), and `:use` with `use`. */
function maturad(reads: Read[], use: { status: number; body?: unknown } = { status: 200 }) {
  const seen: { method: string; path: string; key: string | null; body: string }[] = [];
  const api = new MaturaAPI({
    baseUrl: "http://maturad", clientId: "notes", clientSecret: "s",
    fetch: (async (url: URL, init: RequestInit) => {
      seen.push({ method: init.method!, path: url.pathname, key: new Headers(init.headers).get("idempotency-key"), body: String(init.body) });
      const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });
      if (url.pathname.endsWith(":use")) return json(use.status, use.body ?? { state: "used" });
      if (init.method === "POST") return json(201, { id: "run-42", state: "pending" });
      const next = reads.length > 1 ? reads.shift()! : reads[0]!;
      if (next instanceof Error) throw next;
      return typeof next === "number" ? json(next, {}) : json(200, { id: "run-42", state: next });
    }) as typeof fetch,
  });
  const approved = (o = {}) => withoutRetry(() => api.approved("notes", "t1", "run-42", { pollMs: 10, ...o }));
  return { api, seen, approved, uses: () => seen.filter((r) => r.path.endsWith(":use")).length };
}

describe("approvals", () => {
  it("asks, reads and uses", async () => {
    const { api, seen } = maturad(["pending"]);
    const ask = { id: "run-42", person: "ana", agent: "bot", permission: "note.send", summary: "Send the report" };
    await api.requestApproval("notes", "t1", ask);
    await api.requestApproval("notes", "t1", { ...ask, expiresIn: 3600 });
    assert.equal((await api.getApproval("notes", "t1", "run-42")).state, "pending");
    await api.useApproval("notes", "t1", "a/b");
    assert.deepEqual(seen.map((r) => `${r.method} ${r.path}`), [
      "POST /v1/apps/notes/tenants/t1/approvals", "POST /v1/apps/notes/tenants/t1/approvals",
      "GET /v1/apps/notes/tenants/t1/approvals/run-42", "POST /v1/apps/notes/tenants/t1/approvals/a%2Fb:use"]);
    const body = { id: "run-42", person_id: "ana", agent_id: "bot", permission: "note.send", summary: "Send the report" };
    assert.deepEqual(seen.slice(0, 2).map((r) => JSON.parse(r.body)), [body, { ...body, expires_in: 3600 }]);
    assert.ok(seen[3]!.key, "a repeat after a broken connection is still the first use");
  });

  it("is true only after the use", async () => {
    const m = maturad(["pending", 503, new TypeError("fetch failed"), "pending", "approved"]);
    assert.equal(await m.approved(), true);
    assert.equal(m.uses(), 1);
  });

  it("is false after a refusal, when it ran out or was used, and after the timeout", async () => {
    for (const state of ["refused", "expired", "used"]) {
      const m = maturad(["pending", state]);
      assert.equal(await m.approved(), false, state);
      assert.equal(m.uses(), 0);
    }
    const taken = { type: "urn:matura:problem:approval-not-usable", state: "used" };
    assert.equal(await maturad(["approved"], { status: 409, body: taken }).approved(), false);
    const late = maturad(["pending"]);
    assert.equal(await late.approved({ timeoutMs: 50 }), false);
    assert.equal(late.uses(), 0);
  });

  it("throws what it cannot tell", async () => {
    await assert.rejects(maturad(["approved"], { status: 500 }).approved(), MaturaAPIError);
    await assert.rejects(maturad([404]).approved(), MaturaAPIError);
  });

  it("looks at once when the event came, and then waits again", async () => {
    const m = maturad(["pending", "pending", "approved"]);
    const began = performance.now();
    assert.equal(await m.approved({ pollMs: 300, decided: delay(20) }), true);
    const took = performance.now() - began;
    assert.ok(took > 290 && took < 580, `${took} ms`);
    assert.equal(m.seen.length, 4);
  });
});
