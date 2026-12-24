// SPDX-License-Identifier: Apache-2.0
// The key helper without a server (technical specification §7.9.7). Against real servers and a real maturad:
// scripts/e2e-routing.sh.

import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { MaturaAPIError, NoTenant, RoutingError, TenantKeys, TenantSuspended } from "../src/index.js";

const A = "0192b7a4-6000-7000-8000-00000000000a";
const B = "0192b7a4-6000-7000-8000-00000000000b";

function fake(over: Record<string, unknown> = {}) {
  const state = { asked: 0, password: "one", error: undefined as Error | undefined };
  const api = {
    async bindingCredentials(app: string, tenant: string, service: string) {
      state.asked++;
      if (state.error) throw state.error;
      return {
        type: "redis", provider: "valkey", host: "valkey", port: 6379, username: "u", password: state.password,
        uri: "redis://", sslmode: "disable", key_prefix: `${app}:${service}:${tenant}:`, service, mode: "shared",
        expires_at: new Date(Date.now() + 3_600_000).toISOString(), ...over,
      };
    },
  };
  return { state, keys: new TenantKeys({ api, app: "notes" }) };
}

describe("TenantKeys", () => {
  it("gives each tenant its own names", async () => {
    const { keys } = fake();
    const a = await keys.forTenant(A.toUpperCase());
    const b = await keys.forTenant(B);
    assert.equal(a.key("x"), `notes:cache:${A}:x`);
    assert.equal(a.channel("x"), a.key("x"));
    assert.notEqual(b.key("x"), a.key("x"));
    assert.equal(a.key(`../${B}:x`), a.prefix + `../${B}:x`);
    assert.equal(a.name(a.key("x")), "x");
    assert.throws(() => a.name(b.key("x")), RangeError);
    assert.throws(() => a.pattern(), /shared-mode/);
    assert.equal(a.cluster, false);
  });

  it("gives a tenant with a user of its own its pattern, hash-tagged on a cluster", async () => {
    const { keys } = fake({ mode: "tenant", key_prefix: `{notes$cache:${A}}:` });
    const a = await keys.forTenant(A);
    assert.equal(a.cluster, true);
    assert.equal(a.pattern(), `{notes$cache:${A}}:*`);
  });

  it("holds credentials, asks again when the password is refused and never hides a suspension", async () => {
    const { keys, state } = fake();
    await keys.forTenant(A);
    await Promise.all([keys.forTenant(A), keys.forTenant(A)]);
    assert.equal(state.asked, 1);
    state.password = "two";
    keys.expire(A, "another");
    assert.equal((await keys.forTenant(A)).login.password, "one");
    keys.expire(A, "one");
    assert.deepEqual(await keys.credentials(A)(), { username: "u", password: "two" });
    state.error = new MaturaAPIError(409, { type: "urn:matura:problem:tenant-suspended" }, "suspended");
    keys.handleEvent({ type: "matura.tenant.suspended", data: { object: "tenant", tenant: { id: A } } });
    await assert.rejects(keys.forTenant(A), TenantSuspended);
    await assert.rejects(keys.forTenant(""), NoTenant);
  });

  it("asks once about a tenant that is refused, however many ask at once", async () => {
    const { keys, state } = fake();
    state.error = new MaturaAPIError(409, { type: "urn:matura:problem:tenant-suspended" }, "suspended");
    await Promise.all(Array.from({ length: 100 }, () => assert.rejects(keys.forTenant(A), TenantSuspended)));
    await assert.rejects(keys.forTenant(A), TenantSuspended);
    assert.equal(state.asked, 1);
    state.error = undefined;
    keys.invalidate(A); // as its event does
    await keys.forTenant(A);
    assert.equal(state.asked, 2);
  });

  it("uses no answer that would put a tenant's keys among others'", async () => {
    for (const over of [
      { key_prefix: "notes:cache:" }, { key_prefix: `notes:cache:${B}:` }, { key_prefix: "" }, { type: "postgresql" },
      { mode: "schema" }, { password: "" }, { sslmode: "prefer" },
    ]) {
      await assert.rejects(fake(over).keys.forTenant(A), RoutingError, JSON.stringify(over));
    }
  });
});
