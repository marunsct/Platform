// SPDX-License-Identifier: Apache-2.0
/** The shared vectors (docs/contract/test-vectors.json) that every Matura SDK runs. */

import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  BadSignature, Contract, FieldCipher, FieldError, InvalidEvent, InvalidToken, MaturaAPI, MaturaAPIError, Revocations, Sync, Verifier,
  hasFeature, verifySignature, withPrincipal, type RolePermissions,
} from "../src/index.js";
import { contractDb, stubServer, VECTORS } from "./helpers.js";

describe("signature vectors", () => {
  for (const s of VECTORS.signatures) {
    it(s.name, () => {
      let ok = true;
      try {
        verifySignature(VECTORS.secret, s.body, s.header, { now: s.now });
      } catch (err) {
        assert.ok(err instanceof BadSignature);
        ok = false;
      }
      assert.equal(ok, s.valid);
    });
  }
});

describe("token vectors", () => {
  const t = VECTORS.tokens;
  const verifier = new Verifier({ issuer: t.issuer, audience: t.audience, jwks: t.jwks, now: () => t.now });
  for (const c of t.cases) {
    it(c.name, async () => {
      if (!c.valid) {
        await assert.rejects(verifier.verify(c.token), InvalidToken);
        return;
      }
      const p = await verifier.verify(c.token);
      const want = c.principal;
      assert.equal(p.userId, want.user_id);
      assert.equal(p.tenantId, want.tenant_id);
      assert.equal(p.tenantSlug, want.tenant_slug);
      assert.equal(p.workspaceId, want.workspace_id);
      assert.deepEqual([...p.tenantRoles], want.tenant_roles);
      assert.deepEqual([...p.roles], want.roles);
      assert.deepEqual([...p.permissions], want.permissions);
      assert.equal(p.email, want.email);
      assert.equal(p.placementMode, want.placement_mode);
      assert.equal(p.kind, want.kind);
      assert.deepEqual(p.actor, want.actor === null ? null
        : { sub: want.actor.sub, kind: want.actor.kind, clientId: want.actor.client_id });
      for (const [perm, ok] of Object.entries(want.has)) assert.equal(p.has(perm), ok, perm);
    });
  }
});

describe("revocation vector", () => {
  it("a revocation read from the change feed stops the token", async () => {
    const t = VECTORS.tokens;
    const r = VECTORS.revocation;
    const token = t.cases.find((c: { name: string }) => c.name === r.token).token;
    const revocations = new Revocations({ now: () => t.now });
    const verifier = new Verifier({ issuer: t.issuer, audience: t.audience, jwks: t.jwks, now: () => t.now, revocations });
    await verifier.verify(token);
    const srv = await stubServer(() => [200, { items: r.changes, next_cursor: "2", has_more: false }]);
    try {
      const { db, contract } = await contractDb();
      await db.transaction((x) => contract.saveCursor(x, "1"));
      const api = new MaturaAPI({ baseUrl: srv.url, clientId: "notes", clientSecret: "secret" });
      await new Sync({ api, app: "notes", contract, transaction: db.transaction, revocations }).catchUp();
      await assert.rejects(verifier.verify(token), /revoked/);
    } finally {
      await srv.close();
    }
  });
});

describe("revocation list vectors", () => {
  const t = VECTORS.tokens;
  for (const c of VECTORS.revocation.cases) {
    it(c.name, async () => {
      const revocations = new Revocations({ now: () => t.now });
      await revocations.load({ revocations: async () => c.list }, "notes");
      const verifier = new Verifier({ issuer: t.issuer, audience: t.audience, jwks: t.jwks, now: () => t.now, revocations });
      if (c.valid) await verifier.verify(c.token);
      else await assert.rejects(verifier.verify(c.token), InvalidToken);
    });
  }
});

describe("perms_ref vectors", () => {
  const t = VECTORS.tokens;
  const r = VECTORS.perms_ref;
  const table = (roles: readonly string[]): string[] => roles.flatMap((role) => r.role_permissions[role] ?? []);
  const get = (token: string, source?: RolePermissions): Promise<Response> => {
    const verifier = new Verifier({ issuer: t.issuer, audience: t.audience, jwks: t.jwks, now: () => t.now,
      ...(source ? { rolePermissions: source } : {}) });
    const route = withPrincipal(verifier, (_request, p) => Response.json({ permissions: p.permissions, ref: p.permsRef }),
      { permissions: ["note.read"] });
    return route(new Request("http://app/notes", { headers: { authorization: `Bearer ${token}` } }), undefined);
  };
  for (const c of r.cases) {
    it(c.name, async () => {
      for (const source of [table, async (roles: readonly string[]) => table(roles)]) {
        const answer = await get(c.token, source);
        if (c.permissions.length) assert.deepEqual(await answer.json(), { permissions: c.permissions, ref: null });
        else assert.equal(answer.status, 403);
      }
    });
  }
  it("without rolePermissions, and while they cannot be read", async () => {
    const answer = await get(r.cases[0].token);
    assert.deepEqual([answer.status, (await answer.json() as { detail: string }).detail],
      [r.unconfigured.status, r.unconfigured.detail]);
    const down = await get(r.cases[0].token, () => { throw new Error("db.internal: connection refused"); });
    assert.equal(down.status, 503);
    assert.ok(down.headers.get("retry-after"));
    assert.doesNotMatch(await down.text(), /db\.internal/);
  });
});

describe("invalid event vectors", () => {
  for (const c of VECTORS.invalid_events.cases) {
    it(c.name, () => {
      assert.throws(() => new Contract("postgresql").statements(c.event), InvalidEvent);
    });
  }
});

describe("apply vectors", () => {
  it("applies the events with the version rule (node:sqlite)", async () => {
    const a = VECTORS.apply;
    const { db, contract } = await contractDb();
    const applied: boolean[] = [];
    await db.transaction(async (x) => {
      for (const e of a.events) applied.push(await contract.apply(x, e));
    });
    assert.deepEqual(applied, a.applied);
    for (const [table, want] of Object.entries(a.rows as Record<string, Record<string, unknown>[]>)) {
      const cols = Object.keys(want[0]!);
      const got = db.all(`SELECT ${cols.join(", ")} FROM ${table} ORDER BY ${cols[0]}`).map((row) => {
        if ("permissions" in row) row["permissions"] = JSON.parse(String(row["permissions"]));
        if ("is_default" in row) row["is_default"] = Boolean(row["is_default"]);
        return row;
      });
      assert.deepEqual(got, want, table);
    }
  });
});

/** maturad's data-key endpoints with the vectors' keys: it issues the first and unwraps any of them. */
function keyServer() {
  const f = VECTORS.fields;
  return new MaturaAPI({
    baseUrl: "http://maturad", clientId: f.app, clientSecret: "s",
    fetch: async (input, init) => {
      const path = new URL(String(input)).pathname;
      if (path.endsWith("/data-keys")) return Response.json({ ...f.keys[0], key_version: 1 }, { status: 201 });
      assert.ok(path.endsWith("/data-keys:unwrap"));
      const { wrapped } = JSON.parse(String(init!.body));
      const key = f.keys.find((k: { wrapped: string }) => k.wrapped === wrapped);
      return key ? Response.json({ plaintext: key.plaintext }) : Response.json({}, { status: 422 });
    },
  });
}

describe("field encryption vectors", () => {
  const f = VECTORS.fields;
  for (const c of f.cases) {
    it(c.name, async () => {
      const cipher = new FieldCipher({ api: keyServer(), app: f.app });
      if (!c.valid) {
        await assert.rejects(cipher.decrypt(c.tenant, c.value, c.aad), FieldError);
        return;
      }
      const plain = Buffer.from(c.plaintext, "base64");
      assert.deepEqual(await cipher.decrypt(c.tenant, c.value, c.aad), plain);
      // and what this SDK writes for the same place has the same form and opens again
      const sealed = await cipher.encrypt(c.tenant, plain, c.aad);
      const [prefix, wrapped, body] = sealed.split(":");
      assert.equal(prefix, "mfe1");
      assert.equal(wrapped, Buffer.from(f.keys[0].wrapped, "base64").toString("base64url"));
      assert.equal(body!.length, Buffer.alloc(12 + plain.length + 16).toString("base64url").length);
      assert.ok(!sealed.includes("="));
      assert.deepEqual(await new FieldCipher({ api: keyServer(), app: f.app }).decrypt(c.tenant, sealed, c.aad), plain);
    });
  }
});

describe("quota vectors", () => {
  const q = VECTORS.quota;
  for (const c of q.calls) {
    it(c.name, async () => {
      const api = new MaturaAPI({
        baseUrl: "http://maturad", clientId: q.app, clientSecret: "s",
        fetch: async (input, init) => {
          assert.equal(init!.method, c.request.method);
          assert.equal(new URL(String(input)).pathname, c.request.path);
          assert.deepEqual(init!.body ? JSON.parse(String(init!.body)) : null, c.request.body);
          return Response.json(c.response, { status: c.status });
        },
      });
      if (c.call === "entitlements") {
        const e = await api.entitlements(q.app, q.tenant);
        assert.deepEqual(e, c.response);
        assert.deepEqual([hasFeature(e, "export"), hasFeature(e, "sso"), hasFeature(e, "toString")], [true, false, false]);
      } else if (c.call === "record_usage") {
        assert.deepEqual(await api.recordUsage(q.app, q.tenant, c.args.events), c.result);
      } else {
        // a time given as a Date is sent as RFC 3339
        const quota = await api.consumeQuota(q.app, q.tenant, c.args);
        assert.deepEqual(
          { allowed: quota.allowed, used: quota.used, limit: quota.limit, remaining: quota.remaining, duplicate: quota.duplicate },
          c.result);
      }
    });
  }
});

describe("problem vectors", () => {
  for (const c of VECTORS.problems.cases) {
    it(c.name, async () => {
      const api = new MaturaAPI({
        baseUrl: "http://maturad", clientId: "notes", clientSecret: "s", maxRetries: 0,
        fetch: async () => new Response(c.body, { status: c.status, headers: c.headers }),
      });
      await assert.rejects(api.snapshot("notes"), (err: unknown) => {
        assert.ok(err instanceof MaturaAPIError);
        assert.deepEqual([err.status, err.problem, err.detail, err.retryAfterSeconds ?? null],
          [c.status, c.problem, c.detail, c.retry_after]);
        return true;
      });
    });
  }
});
