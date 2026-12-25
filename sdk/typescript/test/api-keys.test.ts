// SPDX-License-Identifier: Apache-2.0
// API keys (../src/api-keys.ts), and the sign-in kit's routes that take them.

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { inspect } from "node:util";

import { APIKeysUnavailable, MaturaAPI, Principal, apiKeys, type ApiKeysOptions } from "../src/index.js";
import { createSignIn, type SignInOptions } from "../src/signin/index.js";
import { APP, Browser, DATA, Realm, SECRET, app } from "./signin-realm.js";

const KEY = "mk_" + "a".repeat(43);
const OTHER = "mk_" + "b".repeat(43);
const HOLDER = {
  sub: "u1", kind: "human", email: "ana@acme.example", name: "Ana Ito", tid: "t1", tenant: "acme", wid: "w1", troles: [],
  roles: [], perms: ["note.read"], api_key: { id: "k1", name: "nightly export", expires_at: "2027-03-01T10:00:00.123456Z" },
};

class Maturad {
  answers: Record<string, unknown> = { [KEY]: { active: true, ttl: 60, principal: HOLDER } };
  asked: string[] = [];
  status = 200;
  now = 1_000_000;

  fetch = (async (url: string | URL, init: RequestInit) => {
    assert.equal(String(url), "http://maturad/v1/apps/notes/api-keys:verify");
    assert.equal(new Headers(init.headers).get("authorization"), "Basic " + btoa("notes:s"));
    const { key } = JSON.parse(String(init.body)) as { key: string };
    this.asked.push(key);
    if (this.status === 0) throw new TypeError("fetch failed");
    if (this.status !== 200) return Response.json({}, { status: this.status });
    return Response.json(this.answers[key] ?? { active: false });
  }) as typeof fetch;

  keys(options: ApiKeysOptions = {}) {
    return apiKeys({ baseUrl: "http://maturad/", clientId: "notes", clientSecret: "s", fetch: this.fetch }, "notes",
      { now: () => this.now, ...options });
  }
}

describe("API keys", () => {
  it("become a principal, never with a second factor or an agent", async () => {
    const m = new Maturad();
    m.answers[KEY] = { active: true, ttl: 60, principal: { ...HOLDER, acr: "2", amr: ["mfa"], act: { sub: "a1" } } };
    const p = (await m.keys().verify(KEY))!;
    assert.deepEqual([p.userId, p.tenantId, p.tenantSlug, p.workspaceId, p.kind], ["u1", "t1", "acme", "w1", "human"]);
    assert.ok(p.has("note.read") && !p.has("note.write"));
    assert.deepEqual([p.apiKey?.id, p.apiKey?.name, p.apiKey?.expiresAt.getUTCFullYear()], ["k1", "nightly export", 2027]);
    assert.deepEqual([p.mfa, p.actor, p.roles, p.tenantRoles], [false, null, [], []]);
    assert.equal(Principal.fromClaims({ sub: "u1", api_key: { id: "k1" } }).apiKey, undefined, "a token is no key");
  });

  it("work with a MaturaAPI", async () => {
    const m = new Maturad();
    const api = new MaturaAPI({ baseUrl: "http://maturad", clientId: "notes", clientSecret: "s", fetch: m.fetch });
    assert.equal((await apiKeys(api, "notes").verify(KEY))?.userId, "u1");
  });

  it("are asked about once a minute, refused ones after ten seconds", async () => {
    const m = new Maturad();
    const keys = m.keys();
    await keys.verify(KEY);
    assert.equal(await keys.verify(OTHER), null);
    m.now += 9_999;
    assert.ok(await keys.verify(KEY));
    assert.equal(await keys.verify(OTHER), null);
    assert.deepEqual(m.asked, [KEY, OTHER]);
    m.now += 1;
    await keys.verify(OTHER);
    assert.equal(m.asked.length, 3);
    m.now += 50_000;
    m.answers = {}; // revoked
    assert.equal(await keys.verify(KEY), null);
  });

  it("are kept no longer than maturad says, and wrong ones push out no working one", async () => {
    const m = new Maturad();
    m.answers[KEY] = { active: true, ttl: 5, principal: HOLDER };
    const keys = m.keys({ maxEntries: 3 });
    await keys.verify(KEY);
    for (let i = 0; i < 10; i++) await keys.verify("mk_" + String(i).padStart(43, "0"));
    await keys.verify(KEY);
    assert.equal(m.asked.filter((k) => k === KEY).length, 1);
    m.now += 5_000;
    await keys.verify(KEY);
    assert.equal(m.asked.filter((k) => k === KEY).length, 2);
  });

  it("that cannot be one are not asked about", async () => {
    const m = new Maturad();
    for (const v of ["", "mk_", KEY + "a", KEY.slice(0, -1) + "!", KEY + "\n", "eyJhbGciOi.x.y"]) assert.equal(await m.keys().verify(v), null);
    assert.deepEqual(m.asked, []);
  });

  it("are not accepted from memory while maturad is away", async () => {
    for (const status of [0, 401, 429, 500, 503]) {
      const m = new Maturad();
      const keys = m.keys();
      await keys.verify(KEY);
      m.status = status;
      m.now += 59_999;
      assert.ok(await keys.verify(KEY));
      m.now += 1;
      await assert.rejects(keys.verify(KEY), (e) => e instanceof APIKeysUnavailable && !inspect(e).includes(KEY));
      assert.equal(m.asked.length, 2, "one try: the caller waits");
      m.status = 200;
      assert.ok(await keys.verify(KEY));
    }
  });

  it("an answer that makes no sense accepts nobody", async () => {
    for (const answer of [{}, null, { active: true }, { active: true, ttl: 60, principal: { ...HOLDER, tid: "" } }]) {
      const m = new Maturad();
      m.answers[KEY] = answer ?? {};
      await assert.rejects(m.keys().verify(KEY), APIKeysUnavailable);
    }
  });
});

describe("the sign-in kit with API keys", () => {
  const send = (need: object, extra: Partial<SignInOptions>, key = KEY, form?: Record<string, string>) => {
    const realm = new Realm();
    return new Browser(app(createSignIn(realm.options(extra)), need), realm).send("/api", { ...DATA, authorization: `Bearer ${key}` }, form);
  };
  const says = async (r: Response, status: number, code: string) => {
    assert.deepEqual([r.status, r.headers.get("matura-error"), ((await r.json()) as { error: string }).error], [status, code, code]);
  };

  it("a bearer route takes one", async () => {
    const need = { bearer: true, permission: "note.read" };
    const r = await send(need, { apiKeys: new Maturad().keys() });
    assert.equal(await r.text(), "ana@acme.example in acme");
    assert.equal((await send(need, { apiKeys: new Maturad().keys() }, KEY, {})).status, 200, "no cross-site rule");
  });

  it("refuses what a key may not do", async () => {
    const m = new Maturad();
    await says(await send({ bearer: true, stepUp: true }, { apiKeys: m.keys() }), 403, "key_not_allowed");
    await says(await send({ bearer: true, permission: "note.write" }, { apiKeys: m.keys() }), 403, "forbidden");
    await says(await send({ bearer: true }, { apiKeys: m.keys() }, OTHER), 401, "invalid_token");
    await says(await send({ bearer: true }, {}), 401, "invalid_token");
    await says(await send({}, { apiKeys: m.keys() }), 401, "signed_out");
    m.status = 503;
    const r = await send({ bearer: true }, { apiKeys: m.keys() });
    assert.equal(r.headers.get("retry-after"), "5");
    await says(r, 503, "unavailable");
  });

  it("hands the key on to nobody", async () => {
    const kit = createSignIn(new Realm().options({ apiKeys: new Maturad().keys() }));
    const got = await kit.authenticate(new Request(`${APP}/api`, { headers: { authorization: `Bearer ${KEY}` } }), { bearer: true });
    assert.ok(!(got instanceof Response));
    assert.equal(got.session.accessToken, "");
    assert.equal(got.session.expiresAt.getUTCFullYear(), 2027);
    await assert.rejects(got.session.organisations(), /key_not_allowed/);
  });

  it("reads its settings from the environment", async () => {
    const env = { MATURA_ISSUER: "http://localhost:1/realms/m", MATURA_CLIENT_ID: "notes", MATURA_APP_URL: APP,
      MATURA_SESSION_SECRET: SECRET, MATURA_URL: "http://localhost:1", MATURA_APP_SECRET: "s" };
    const ask = async (environment: Record<string, string>) => {
      const r = await createSignIn.fromEnv({ log: () => {} }, environment).authenticate(
        new Request(`${APP}/api`, { headers: { authorization: `Bearer ${KEY}` } }), { bearer: true });
      return (r as Response).status;
    };
    assert.equal(await ask(env), 503, "maturad is asked, and is not there");
  });
});
