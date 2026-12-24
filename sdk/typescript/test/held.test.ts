// SPDX-License-Identifier: Apache-2.0
// What the tenant routers hold for each tenant, on a clock of the test's own (sdk/go/internal/held/held_test.go).
import assert from "node:assert/strict";
import { it, mock } from "node:test";

import { HeldCache } from "../src/held.js";

const away = new Error("away");
const refusal = new Error("refused");

/** Lets everything that is due settle. */
const settle = (): Promise<void> => new Promise((resolve) => setImmediate(resolve));

async function pass(ms: number): Promise<void> {
  mock.timers.tick(ms);
  await settle();
}

it("holds a value, renews it beside the callers and remembers a refusal", async () => {
  mock.timers.enable({ apis: ["setTimeout", "Date"], now: 1_800_000_000_000 });
  try {
    // a maturad that takes as long and answers as told
    let asked = 0;
    let refused = 0;
    let takes = 0;
    let error: Error | undefined;
    const c = new HeldCache<number>({
      maxAgeMs: 60_000,
      now: Date.now,
      fetch: async () => {
        const n = ++asked;
        const e = error;
        if (takes) await new Promise((resolve) => setTimeout(resolve, takes));
        if (e) throw e;
        return { value: n, expiresAt: Date.now() + 86_400_000 };
      },
      judge: (_t, err) => ({ answer: err, passing: err !== refusal }),
      changing: () => new Error("changing"),
      refused: () => refused++,
      kept: () => {},
    });
    const want = async (value: number | Error | RegExp, within: number): Promise<void> => {
      const started = Date.now();
      let got: unknown;
      let done = false;
      c.get("a").catch((err: unknown) => err).then((v) => {
        got = v;
        done = true;
      });
      await settle();
      while (!done && Date.now() - started < within) await pass(100);
      assert.ok(done, `no answer within ${within} ms`);
      if (value instanceof RegExp) assert.match(String(got), value);
      else assert.equal(got, value);
    };
    await want(1, 0);
    await pass(44_000);
    await want(1, 0);
    assert.equal(asked, 1, "asked before it was due");
    // from three quarters of maxAge on, beside the callers
    takes = 3_000;
    await pass(2_000);
    await want(1, 0);
    await want(1, 0);
    await pass(4_000);
    await want(2, 0);
    // older than maxAge: waited for, though not for long
    takes = 500;
    await pass(120_000);
    await want(3, 500);
    takes = 3_600_000;
    await pass(120_000);
    await want(3, 1_000);
    await want(3, 0);
    // maturad stays away: no caller waits again, until the value is an hour old
    await pass(20_000);
    let before = asked;
    for (let i = 0; i < 170; i++) {
      await want(3, 0);
      await pass(20_000);
    }
    assert.ok(asked > before, "never asked again");
    await pass(600_000);
    await want(/TimeoutError/, 10_000);
    // a passing failure is not remembered when nothing is held
    takes = 0;
    error = away;
    await want(away, 0);
    before = asked;
    await want(away, 0);
    assert.equal(asked, before + 1);
    // a refusal takes the value away and is remembered for 5 seconds
    error = undefined;
    await want(asked + 1, 0);
    error = refusal;
    await pass(120_000);
    await want(refusal, 0);
    before = asked;
    error = undefined;
    await pass(4_000);
    await want(refusal, 0);
    assert.deepEqual([asked, refused], [before, 1]);
    await pass(1_000);
    await want(before + 1, 0);
    // an answer that predates forget is not used
    takes = 1_000;
    c.forget("a");
    setTimeout(() => c.forget("a"), 500);
    await want(before + 3, 2_000);
    c.expire("a", () => false);
    await want(before + 3, 0);
    takes = 0;
    c.expire("a", () => true);
    await want(before + 4, 0);
    // forgotten each time it was fetched
    takes = 1_000;
    c.forget("a");
    for (const at of [500, 1_500, 2_500]) setTimeout(() => c.forget("a"), at);
    await want(/changing/, 3_000);
  } finally {
    mock.timers.reset();
  }
});
