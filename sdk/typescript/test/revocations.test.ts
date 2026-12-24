// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { FakeIssuer, InvalidToken, Revocations, Verifier } from "../src/index.js";

const iso = (s: number) => new Date(s * 1000).toISOString();
const now = () => Date.now() / 1000;

describe("Revocations", () => {
  it("stop revoked tokens before they expire", async () => {
    const iss = new FakeIssuer({ audience: "notes" });
    const revs = new Revocations();
    const v = new Verifier({ issuer: iss.issuer, audience: "notes", jwks: iss.jwks, revocations: revs });
    const old = Math.trunc(now()) - 60;
    const token = iss.token({ userId: "u1", tenantId: "t1", now: old, extra: { sid: "s1" } });
    await v.verify(token);

    assert.ok(revs.apply({ type: "matura.revocation.created", data: { object: "revocation", version: 3,
      revocation: { id: "r1", user_id: "u1", tenant_id: null, session_id: "s2", not_before: iso(now()) } } }));
    await v.verify(token); // another session

    revs.add({ id: "r2", user_id: "u1", tenant_id: "t1", not_before: iso(now()) });
    await assert.rejects(v.verify(token), (e: unknown) => e instanceof InvalidToken && /revoked/.test(e.message));
    await v.verify(iss.token({ userId: "u1", tenantId: "t2", now: old })); // another tenant
    await v.verify(iss.token({ userId: "u1", tenantId: "t1", now: Math.trunc(now()) + 10 })); // issued after

    revs.add({ id: "r3", user_id: "agent", not_before: iso(now()) });
    await assert.rejects(v.verify(iss.token({ userId: "u9", tenantId: "t1", now: old, extra: { act: { sub: "agent" } } })), InvalidToken);

    revs.add({ id: "r4", user_id: "u7", actor_id: "a2", not_before: iso(now()) });
    await assert.rejects(v.verify(iss.token({ userId: "u7", tenantId: "t1", now: old, extra: { act: { sub: "a2" } } })), InvalidToken);
    await v.verify(iss.token({ userId: "u7", tenantId: "t1", now: old }));
    await v.verify(iss.token({ userId: "u7", tenantId: "t1", now: old, extra: { act: { sub: "a3" } } }));

    revs.add({ id: "old", user_id: "x", not_before: iso(now() - 3600) });
    assert.equal(revs.size, 4);
    assert.ok(!revs.apply({ type: "matura.user.updated", data: { object: "user", user: {} } }));
  });

  it("poll until aborted, through failed loads", { timeout: 5000 }, async () => {
    const revs = new Revocations();
    const stop = new AbortController();
    const errors: unknown[] = [];
    let calls = 0;
    const api = { revocations: async () => {
      calls++;
      if (calls === 1) throw new Error("down");
      if (calls === 3) stop.abort();
      return { items: [{ id: `r${calls}`, user_id: "u1", not_before: iso(now()) }] };
    } };
    await revs.poll(api, "notes", { intervalMs: 5, signal: stop.signal, onError: (e) => errors.push(e) });
    assert.equal(calls, 3);
    assert.equal(errors.length, 1);
    assert.equal(revs.size, 2);

    const waiting = new AbortController(); // aborting during the pause ends it too
    const done = revs.poll(api, "notes", { intervalMs: 60_000, signal: waiting.signal });
    setTimeout(() => waiting.abort(), 20);
    await done;
    assert.equal(calls, 4);
    await revs.poll(api, "notes", { signal: waiting.signal }); // already aborted: no load
    assert.equal(calls, 4);
  });

  it("load from the API", async () => {
    const revs = new Revocations();
    await revs.load({ revocations: async (app: string) => {
      assert.equal(app, "notes");
      return { items: [{ id: "r1", user_id: "u1", tenant_id: null, session_id: null, not_before: iso(now()) }] };
    } }, "notes");
    assert.equal(revs.size, 1);
    assert.ok(revs.revoked({ sub: "u1", iat: Math.trunc(now()) - 5 }));
  });
});
