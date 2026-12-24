// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { createServer, type IncomingMessage } from "node:http";
import type { AddressInfo } from "node:net";
import { describe, it } from "node:test";
import { setTimeout as delay } from "node:timers/promises";

import {
  FakeIssuer, Forbidden, InvalidToken, Principal, TenantSuspended, Verifier, authenticate, currentPrincipal,
  maturaMiddleware, requirePermission, requireTenant, sign, signedEvent, verifySignature, webhookHandler, withPrincipal,
} from "../src/index.js";
import { contractDb } from "./helpers.js";

describe("authenticate and requirePermission", () => {
  const iss = new FakeIssuer({ audience: "agentcanvas" });
  const v = new Verifier({ issuer: iss.issuer, audience: "agentcanvas", jwks: iss.jwks });
  const t = randomUUID();

  it("checks the token and the permission", async () => {
    await assert.rejects(authenticate(v, {}), InvalidToken);
    await assert.rejects(authenticate(v, { authorization: "Basic x" }), InvalidToken);
    const reader = await authenticate(v, { Authorization: "Bearer " + iss.token({ tenantId: t, perms: ["workflow.read"] }) });
    assert.throws(() => requirePermission(reader, "workflow.write"), (err: unknown) => {
      assert.ok(err instanceof Forbidden);
      assert.equal(err.status, 403);
      assert.match(err.message, /workflow\.write/);
      return true;
    });
    const writer = await authenticate(v, new Headers({ authorization: "Bearer " + iss.token({ tenantId: t, perms: ["workflow.write"] }) }));
    assert.equal(requirePermission(writer, "workflow.write").tenantId, t);
    assert.equal(requireTenant(writer), writer);
    assert.throws(() => requireTenant(new Principal({ ...writer, tenantId: null })), Forbidden);
    const multi = await authenticate(v, { authorization: ["Bearer " + iss.token({ perms: ["*"] })] });
    requirePermission(multi, "a", "b");
  });
});

describe("maturaMiddleware", () => {
  const iss = new FakeIssuer({ audience: "notes" });
  const v = new Verifier({ issuer: iss.issuer, audience: "notes", jwks: iss.jwks });
  const t = randomUUID();

  async function served(headers: Record<string, string>, options: Parameters<typeof maturaMiddleware>[1] = {}) {
    // each request is served with its own principal, also after an await
    const server = createServer((req, res) => {
      const request = req as IncomingMessage & { principal?: Principal };
      maturaMiddleware(v, options)(request, res, async (err) => {
        if (err) {
          res.statusCode = 500;
          return res.end(String(err));
        }
        await delay(Math.random() * 5);
        res.end(JSON.stringify([currentPrincipal()?.userId, request.principal?.userId]));
      });
    });
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    try {
      const url = `http://127.0.0.1:${(server.address() as AddressInfo).port}/`;
      return await Promise.all([headers, headers].map(async (h) => {
        const r = await fetch(url, { headers: h });
        return { status: r.status, headers: r.headers, body: await r.text() };
      }));
    } finally {
      server.close();
    }
  }

  it("puts the principal into the request and its async context", async () => {
    const users = [randomUUID(), randomUUID(), randomUUID()];
    const answers = await Promise.all(users.map((userId) =>
      served({ authorization: "Bearer " + iss.token({ userId, tenantId: t, perms: ["note.read"] }) })));
    answers.forEach((two, i) => two.forEach((a) => assert.deepEqual(JSON.parse(a.body), [users[i], users[i]])));
    assert.equal(currentPrincipal(), undefined);
  });

  it("answers refusals as problem+json and hands other errors on", async () => {
    const token = "Bearer " + iss.token({ perms: ["note.read"] });
    const [unsigned] = await served({});
    assert.equal(unsigned!.status, 401);
    assert.equal(unsigned!.headers.get("www-authenticate"), 'Bearer realm="matura"');
    assert.equal(unsigned!.headers.get("content-type"), "application/problem+json");
    const [forbidden] = await served({ authorization: token }, { permissions: ["note.write"] });
    assert.equal(forbidden!.status, 403);
    assert.match(JSON.parse(forbidden!.body).detail, /note\.write/);
    assert.equal((await served({ authorization: token }, { tenant: true }))[0]!.status, 403);
    const [failed] = await served({ authorization: token }, { onPrincipal: () => Promise.reject(new Error("no database")) });
    assert.deepEqual([failed!.status, failed!.body], [500, "Error: no database"]);
    const down = new Verifier({ issuer: iss.issuer, audience: "notes", jwksUrl: "http://127.0.0.1:1/certs" });
    const answer = await withPrincipal(down, () => new Response("never"))(
      new Request("http://app/", { headers: { authorization: token } }), undefined);
    assert.equal(answer.status, 503);
    assert.ok(Number(answer.headers.get("retry-after")) > 0);
  });

  it("wraps a Next.js route handler", async () => {
    const user = randomUUID();
    const route = withPrincipal(v, async (_request, principal, context: { params: { id: string } }) => {
      await delay(1);
      if (context.params.id === "gone") throw new TenantSuspended(t, "the organisation is suspended");
      if (context.params.id === "boom") throw new Error("boom");
      return Response.json([principal.userId, currentPrincipal()?.userId]);
    }, { permissions: ["note.read"] });
    const request = (perms: string[]) => new Request("http://app/notes", {
      headers: { authorization: "Bearer " + iss.token({ userId: user, perms }) },
    });
    assert.deepEqual(await (await route(request(["note.read"]), { params: { id: "1" } })).json(), [user, user]);
    assert.equal((await route(request([]), { params: { id: "1" } })).status, 403);
    assert.equal((await route(new Request("http://app/notes"), { params: { id: "1" } })).status, 401);
    const suspended = await route(request(["*"]), { params: { id: "gone" } });
    assert.deepEqual([suspended.status, (await suspended.json() as { type: string }).type],
      [403, "urn:matura:problem:tenant-suspended"]);
    await assert.rejects(route(request(["*"]), { params: { id: "boom" } }), /boom/);
  });
});

describe("webhookHandler", () => {
  const t = randomUUID();
  const event = {
    id: "evt_1", type: "matura.tenant.created",
    data: { object: "tenant", version: 3, tenant: { id: t, slug: "acme", name: "Acme", kind: "company", status: "active" } },
  };

  it("verifies, applies once, and refuses forgeries", async () => {
    const { db, contract } = await contractDb();
    const handle = webhookHandler({ secret: "whsec_1", contract, transaction: db.transaction });
    const { body, headers } = signedEvent("whsec_1", event);

    const forged = await handle(body, { ...headers, "Matura-Signature": "t=1,v1=00" });
    assert.equal(forged.status, 401);
    assert.match(JSON.parse(forged.body).detail, /too old/);
    assert.equal((await handle(body, {})).status, 401);
    assert.equal((await handle(body + " ", headers)).status, 401);

    assert.deepEqual(await handle(body, headers), { status: 204, body: "" });
    assert.deepEqual(await handle(Buffer.from(body), headers), { status: 204, body: "" }); // repeat: skipped
    assert.deepEqual(db.all("SELECT name, version FROM matura_tenant"), [{ name: "Acme", version: 3 }]);
    assert.deepEqual(db.all("SELECT event_id FROM matura_inbox"), [{ event_id: "evt_1" }]);
  });

  it("refuses a body over the limit before looking at its signature", async () => {
    const { db, contract } = await contractDb();
    const handle = webhookHandler({ secret: "s", contract, db: db.executor });
    const big = "x".repeat(2 << 20);
    for (const raw of [big, Buffer.from(big)]) {
      // signed or not, it is too large
      assert.equal((await handle(raw, { "matura-signature": sign("s", raw) })).status, 413);
      assert.equal((await handle(raw, {})).status, 413);
    }
    assert.equal((await handle("x".repeat(1 << 20), {})).status, 401, "the limit itself is accepted");
    assert.equal((await handle("x".repeat((1 << 20) + 1), {})).status, 413);

    const small = webhookHandler({ secret: "s", contract, db: db.executor, maxBytes: 10 });
    assert.equal((await small("éééééé", {})).status, 413, "bytes are counted, not characters");
    assert.equal((await small("ééééé", {})).status, 401);
  });

  it("answers 400 for a body that is not a Matura event", async () => {
    const { db, contract } = await contractDb();
    const handle = webhookHandler({ secret: "s", contract, db: db.executor });
    for (const raw of ["not json", "[1]", "null"]) {
      const res = await handle(raw, { "matura-signature": sign("s", raw) });
      assert.equal(res.status, 400, raw);
    }
    const bad = { id: "evt_2", type: "matura.user.created", data: { object: "user", version: 1, user: { id: randomUUID() } } };
    const s = signedEvent("s", bad);
    const res = await handle(s.body, s.headers);
    assert.equal(res.status, 400);
    assert.match(res.body, /status/);
    assert.deepEqual(db.all("SELECT * FROM matura_inbox"), []);
  });

  it("accepts any of several secrets during a rotation, and an injected clock", async () => {
    const { db, contract } = await contractDb();
    const handle = webhookHandler({ secret: ["old", "new"], contract, transaction: db.transaction, now: () => 5000 });
    const s = signedEvent("new", event, 5100);
    assert.equal((await handle(s.body, s.headers)).status, 204);
    const stale = signedEvent("new", { ...event, id: "evt_2" }, 4000);
    assert.equal((await handle(stale.body, stale.headers)).status, 401);
  });

  it("needs a secret that is not empty", async () => {
    const { db, contract } = await contractDb();
    for (const secret of ["", new Uint8Array(), [], ["whsec_1", ""], undefined as unknown as string]) {
      assert.throws(() => webhookHandler({ secret, contract, db: db.executor }), /secret/);
    }
    assert.throws(() => verifySignature("", "{}", sign("", "{}")), /secret is empty/);
  });

  it("lets database errors through, so Matura retries", async () => {
    const { contract } = await contractDb();
    const handle = webhookHandler({
      secret: "s", contract, db: { query: async () => { throw new Error("db down"); } },
    });
    const s = signedEvent("s", event);
    await assert.rejects(handle(s.body, s.headers), /db down/);
  });
});
