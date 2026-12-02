// SPDX-License-Identifier: Apache-2.0
/** The data-key cache of {@link FieldCipher} (the wire format is in vectors.test.ts). */
import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import { describe, it } from "node:test";
import { setTimeout as delay } from "node:timers/promises";

import {
  FieldCipher, FieldError, MaturaAPIError, TenantKeyDestroyed, TenantKeyUnavailable, type DataKeySource,
  type FieldCipherOptions,
} from "../src/index.js";

/** maturad's data keys: it remembers what it sealed, per tenant. */
function keys() {
  const sealed = new Map<string, Buffer>();
  const state = { issued: 0, opened: 0, status: 200, delayMs: 0 };
  const refuse = (): void => {
    if (state.status !== 200) throw new MaturaAPIError(state.status, {}, "refused");
  };
  const source: DataKeySource = {
    async newDataKey(_app, tenant) {
      await delay(state.delayMs);
      refuse();
      state.issued++;
      const [plaintext, wrapped] = [randomBytes(32), randomBytes(48)];
      sealed.set(`${tenant}/${wrapped.toString("hex")}`, Buffer.from(plaintext));
      return { plaintext, wrapped, keyVersion: 1 };
    },
    async unwrapDataKey(_app, tenant, wrapped) {
      await delay(state.delayMs);
      refuse();
      state.opened++;
      const plain = sealed.get(`${tenant}/${Buffer.from(wrapped).toString("hex")}`);
      if (!plain) throw new MaturaAPIError(422, {}, "not this tenant's");
      return Buffer.from(plain);
    },
  };
  const cipher = (o: Partial<FieldCipherOptions> = {}) => new FieldCipher({ api: source, app: "notes", ...o });
  return { state, cipher };
}

interface Inside {
  current: Map<string, { key: Buffer }>;
  opened: Map<string, { tenant: string }>;
  byAge: Set<string>;
}

describe("FieldCipher", () => {
  it("uses one data key per tenant and hour, and asks again about opened ones after 5 minutes", async () => {
    const { state, cipher } = keys();
    let now = 1_000_000;
    const c = cipher({ now: () => now });
    const a = await c.encrypt("t1", "ana", "p:1");
    await c.encrypt("t1", "bo", "p:2");
    await c.encrypt("t2", "cy");
    assert.equal(String(await c.decrypt("t1", a, "p:1")), "ana");
    assert.deepEqual([state.issued, state.opened], [2, 0]);
    now += 3_599_999;
    await c.encrypt("t1", "d");
    assert.equal(state.issued, 2);
    now += 1;
    await c.encrypt("t1", "d");
    assert.equal(state.issued, 3);
    assert.equal(String(await c.decrypt("t1", a, "p:1")), "ana");
    now += 299_999;
    await c.decrypt("t1", a, "p:1");
    assert.equal(state.opened, 1);
    now += 1;
    await c.decrypt("t1", a, "p:1");
    assert.equal(state.opened, 2);
  });

  it("is bounded, and forgets one tenant", async () => {
    const { cipher } = keys();
    const writer = cipher();
    const values: string[] = [];
    for (let i = 0; i < 30; i++) values.push(await writer.encrypt(`t${i}`, "x"));
    const reader = cipher({ maxKeys: 10 });
    const inside = reader as unknown as Inside;
    for (const [i, v] of values.entries()) await reader.decrypt(`t${i}`, v);
    assert.deepEqual([inside.opened.size, inside.byAge.size], [10, 10]);
    for (let i = 0; i < 30; i++) await reader.encrypt(`t${i}`, "y");
    assert.equal(inside.current.size, 10);
    assert.ok(inside.opened.size <= 10);
    const key = inside.current.get("t29")!.key;
    reader.forget("t29");
    assert.deepEqual(key, Buffer.alloc(32), "overwritten");
    assert.ok(!inside.current.has("t29") && inside.current.has("t28"));
    assert.deepEqual([...inside.opened.values()].map((o) => o.tenant).sort(),
      Array.from({ length: 9 }, (_, i) => `t${i + 20}`));
  });

  it("uses a key only for the tenant it was given for", async () => {
    const { state, cipher } = keys();
    const c = cipher();
    const v = await c.encrypt("t1", "x");
    await assert.rejects(c.decrypt("t2", v), MaturaAPIError);
    assert.equal(state.opened, 1);
    await assert.rejects(c.decrypt("t1", "plain"), FieldError);
  });

  it("says why maturad gives no key", async () => {
    const { state, cipher } = keys();
    const v = await cipher().encrypt("t1", "x");
    for (const [status, error] of [[410, TenantKeyDestroyed], [503, TenantKeyUnavailable], [500, MaturaAPIError]] as const) {
      state.status = status;
      const c = cipher();
      await assert.rejects(c.decrypt("t1", v), error);
      await assert.rejects(c.encrypt("t1", "x"), error);
      state.status = 200;
      await c.encrypt("t1", "x"); // a failure is not kept
    }
  });

  it("asks for one data key at a time, and every caller can use it", async () => {
    const { state, cipher } = keys();
    state.delayMs = 20;
    const c = cipher({ maxKeys: 1 });
    // t2's key pushes t1's out of the cache before the callers of t1 go on: they still encrypt with a good copy
    const values = await Promise.all([
      ...Array.from({ length: 20 }, () => c.encrypt("t1", "x")), c.encrypt("t2", "y"),
    ]);
    assert.equal(state.issued, 2);
    assert.equal(new Set(values.slice(0, 20).map((v) => v.split(":")[1])).size, 1);
    const reader = cipher();
    for (const v of values.slice(0, 20)) assert.equal(String(await reader.decrypt("t1", v)), "x");
  });

  it("keeps nothing that was on its way when the tenant was forgotten", async () => {
    const { state, cipher } = keys();
    state.delayMs = 20;
    const c = cipher();
    const inside = c as unknown as Inside;
    const pending = c.encrypt("t1", "x");
    await delay(5);
    c.forget("t1");
    await pending;
    assert.deepEqual([inside.current.size, inside.opened.size], [0, 0]);
  });
});
