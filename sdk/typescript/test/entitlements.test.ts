// SPDX-License-Identifier: Apache-2.0
/** `EntitlementCache` (the calls are in vectors.test.ts). */
import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { setImmediate as settle } from "node:timers/promises";

import { EntitlementCache, MaturaAPIError, type TenantEntitlements } from "../src/index.js";

function plans() {
  const state = { calls: [] as string[], fail: false, version: 1, hang: undefined as Promise<void> | undefined };
  let now = 1_000_000;
  const api = {
    async entitlements(_app: string, tenant: string): Promise<TenantEntitlements> {
      state.calls.push(tenant);
      await state.hang;
      if (state.fail) throw new MaturaAPIError(503, {}, "down");
      return { tenant_id: tenant, features: { export: true }, meters: [], version: state.version };
    },
  };
  const cache = (maxTenants?: number) => new EntitlementCache({
    api, app: "notes", now: () => now, ...(maxTenants ? { maxTenants } : {}),
  });
  return { state, cache, pass: (ms: number) => void (now += ms) };
}

describe("EntitlementCache", () => {
  it("serves stale entitlements at once, with one refresh and a back-off", async () => {
    const { state, cache, pass } = plans();
    const c = cache();
    assert.equal(await c.has("t1", "export"), true);
    pass(31_000);
    let release!: () => void;
    state.hang = new Promise((resolve) => (release = resolve)); // maturad hangs
    for (let i = 0; i < 50; i++) assert.equal((await c.get("t1")).version, 1);
    assert.equal(state.calls.length, 2);
    state.fail = true;
    release();
    await settle();
    assert.equal((await c.get("t1")).version, 1);
    assert.ok(c.lastError("t1") instanceof MaturaAPIError);
    assert.equal(state.calls.length, 2, "backing off");
    pass(5_000);
    state.fail = false;
    state.version = 2;
    assert.equal((await c.get("t1")).version, 1);
    await settle();
    assert.equal((await c.get("t1")).version, 2);
    assert.equal(c.lastError("t1"), undefined);
    c.forget("t1");
    state.version = 3;
    assert.equal((await c.get("t1")).version, 3);
  });

  it("makes a tenant never seen wait, once for everyone", async () => {
    const { state, cache } = plans();
    const c = cache();
    const all = await Promise.all(Array.from({ length: 10 }, () => c.get("t1")));
    assert.deepEqual([new Set(all.map((e) => e.version)).size, state.calls], [1, ["t1"]]);
    state.fail = true;
    await assert.rejects(c.get("t2"), MaturaAPIError);
    await assert.rejects(c.get("t2"), MaturaAPIError); // at once, within the back-off
    assert.deepEqual(state.calls, ["t1", "t2"]);
    assert.equal(await c.has("t2", "export"), false);
  });

  it("is bounded", async () => {
    const { state, cache } = plans();
    const c = cache(3);
    for (const t of ["a", "b", "c", "a", "d", "a", "c", "b"]) await c.get(t);
    assert.deepEqual(state.calls, ["a", "b", "c", "d", "b"]);
  });
});
