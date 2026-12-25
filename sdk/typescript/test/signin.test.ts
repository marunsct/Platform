// SPDX-License-Identifier: Apache-2.0
// The sign-in kit's core on fetch's Request and Response (contract §13). What the checker cannot see is here.

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { inspect } from "node:util";

import { Revocations } from "../src/index.js";
import { createSignIn, memoryStore, type SessionStore, type SignInOptions } from "../src/signin/index.js";
import { repoFile } from "./helpers.js";
import { ACME, APP, BETA, Browser, DATA, OWN, PAGE, Realm, SECRET, SECRET2, app } from "./signin-realm.js";

const SESSION = "matura_8000";

function setup(extra: Partial<SignInOptions> = {}, need = {}) {
  const realm = new Realm();
  const kit = createSignIn(realm.options(extra));
  return { realm, kit, browser: new Browser(app(kit, need), realm) };
}

async function error(r: Response, status: number, code: string): Promise<Record<string, unknown>> {
  assert.equal(r.status, status);
  assert.equal(r.headers.get("matura-error"), code);
  assert.equal(r.headers.get("cache-control"), "no-store");
  if (r.headers.get("content-type")?.startsWith("text/html")) return {};
  const body = (await r.json()) as Record<string, unknown>;
  assert.equal(body["error"], code);
  return body;
}

const refusal = (description: string) => ({ status: 403, body: { error: "access_denied", error_description: description } });

describe("sign-in: settings", () => {
  const good = new Realm().options();
  it("refuses to start with a bad one, and says which", () => {
    for (const [option, value] of Object.entries({
      issuer: "", clientId: "", appUrl: "http://notes.example.com", sessionSecret: "c2hvcnQ=", prefix: "auth",
      afterSignIn: "https://other.example", afterSignOut: "//other.example", signOut: "all", maturaUrl: "matura",
    })) assert.throws(() => createSignIn({ ...good, [option]: value }), new RegExp(option), option);
    for (const issuer of ["http://id.example.com/realms/matura", "id.example.com"]) {
      assert.throws(() => createSignIn({ ...good, issuer }), /issuer \(MATURA_ISSUER\)/);
    }
    assert.throws(() => createSignIn({ ...good, sessionSecret: "c2hvcnQ=" }), (e: Error) => !e.message.includes("c2hvcnQ"));
  });

  it("reads the environment, and options win", () => {
    const env = { MATURA_ISSUER: "http://localhost:1/realms/m/", MATURA_AUDIENCE: "notes", MATURA_APP_URL: APP, MATURA_SESSION_SECRET: SECRET };
    assert.equal(createSignIn.fromEnv({}, env).prefix, "/auth");
    assert.equal(createSignIn.fromEnv({ prefix: "/login" }, env).prefix, "/login");
    assert.throws(() => createSignIn.fromEnv({}, { ...env, MATURA_AUDIENCE: "" }), /clientId \(MATURA_CLIENT_ID\) is missing/);
  });

  it("without settings a Next.js build passes, and the first use fails", async () => {
    process.env["NEXT_PHASE"] = "phase-production-build";
    try {
      const kit = createSignIn.fromEnv({}, {});
      await assert.rejects(async () => kit.handle(new Request(`${APP}/auth/me`)), /issuer/);
      const dynamic = new Error("this page is made at each request"); // how headers() of Next.js ends a prerendering
      const next = { headers: () => { throw dynamic; }, redirect: () => assert.fail(), NextResponse: { next: () => assert.fail() } };
      for (const read of ["session", "requireSession"] as const) {
        await assert.rejects(createSignIn.fromEnv({ next }, {})[read](), dynamic);
      }
    } finally {
      delete process.env["NEXT_PHASE"];
    }
  });
});

for (const mode of ["cookie", "store"] as const) {
  const start = (extra: Partial<SignInOptions> = {}, need = {}) => {
    const realm = new Realm();
    const store = mode === "store" ? { store: memoryStore({ now: () => realm.clock }) } : {};
    const kit = createSignIn(realm.options({ ...store, ...extra }));
    return { realm, kit, browser: new Browser(app(kit, need), realm) };
  };

  describe(`sign-in with a ${mode}`, () => {
    it("signs in, comes back to the page, and shows no token", async () => {
      const { realm, browser } = start();
      const r = await browser.open("/notes?q=a%20b");
      assert.equal(r.at, "/notes?q=a%20b");
      assert.equal(await r.text(), "ana@acme.test in acme");
      assert.deepEqual([...browser.cookies.keys()], [SESSION]);
      const me = await browser.send("/auth/me?permission=note.read&permission=note.write", DATA);
      assert.deepEqual(await me.json(), {
        user: { id: "ana", email: "ana@acme.test", name: "Ana" }, organisation: ACME, organisation_roles: ["member"],
        roles: ["editor"], permissions: ["note.read"], step_up: false, portal_url: "https://matura.test/portal/",
        allowed: { "note.read": true, "note.write": false },
      });
      assert.equal(realm.to("openid-configuration").length, 1);
    });

    it("makes a new session at every sign-in", async () => {
      const deleted: string[] = [];
      const memory = memoryStore();
      const store: SessionStore = { ...memory, delete: (id) => (deleted.push(id), memory.delete(id)) };
      const { browser } = start(mode === "store" ? { store } : {});
      const before = (await browser.signIn()).cookies.get(SESSION)!;
      const after = (await browser.signIn()).cookies.get(SESSION)!;
      assert.notEqual(before, after);
      if (mode === "cookie") return;
      const id = (value: string) => value.split(".")[2]!;
      assert.notEqual(id(before), id(after));
      assert.deepEqual(deleted, [id(before)]);
      browser.cookies.set(SESSION, before);
      await error(await browser.send("/notes", DATA), 401, "signed_out");
      // the id is not enough: the second half counts
      browser.cookies.set(SESSION, after.slice(0, -1) + (after.endsWith("A") ? "E" : "A"));
      await error(await browser.send("/notes", DATA), 401, "signed_out");
      browser.cookies.set(SESSION, after);
      assert.equal((await browser.send("/notes", DATA)).status, 200);
    });

    it("two sessions refresh at the same time, each once", async () => {
      const { realm, browser } = start();
      const other = browser.clone();
      realm.life = 20;
      await browser.signIn();
      await other.signIn();
      realm.life = 300;
      realm.delay = 30;
      const tabs = [browser, browser.clone(), other, other.clone()];
      const answers = await Promise.all(tabs.map((t) => t.send("/notes")));
      assert.deepEqual(answers.map((a) => a.status), [200, 200, 200, 200]);
      const used = realm.refreshes.map((c) => c.form.get("refresh_token"));
      assert.equal(used.length, 2);
      assert.equal(new Set(used).size, 2);
      assert.deepEqual(realm.refreshes.map((c) => c.form.get("matura_tenant")), [ACME.id, ACME.id]);
      assert.equal(realm.refreshes[0]!.form.get("client_secret"), "s3cret");
    });

    it("a refresh for another person or organisation ends the session", async () => {
      for (const claims of [{ sub: "eve" }, { tid: BETA.id, tenant: BETA.slug }]) {
        const { realm, browser } = start();
        realm.life = 20;
        await browser.signIn();
        realm.claims = claims;
        await error(await browser.send("/notes", DATA), 401, "signed_out");
        assert.equal(browser.cookies.size, 0);
      }
    });

    it("refusals at a refresh: what stays and what ends", async () => {
      for (const [description, status, code] of [
        ["not_a_member", 403, "not_a_member"], ["tenant_suspended", 403, "tenant_suspended"],
        ["mfa_required", 401, "step_up_required"], ["session_expired", 401, "signed_out"],
      ] as const) {
        const { realm, browser } = start();
        realm.life = 20;
        const other = await browser.clone().signIn();
        await browser.signIn();
        realm.refuse = refusal(description);
        const page = await other.send("/notes?a=1");
        const body = await error(await browser.send("/notes?a=1", DATA), status, code);
        assert.equal(browser.cookies.has(SESSION), description !== "session_expired", description);
        const to = new URL(page.headers.get("location") ?? "/none", APP);
        if (status === 403) {
          assert.equal(page.status, 403);
          assert.match(await page.text(), /Choose another organisation/);
          continue;
        }
        assert.equal(to.pathname, "/auth/sign-in");
        assert.equal(to.searchParams.get("organisation"), ACME.id);
        assert.equal(to.searchParams.get("return_to"), "/notes?a=1");
        assert.equal(to.searchParams.get("step_up"), description === "mfa_required" ? "1" : null);
        assert.match(String(body["sign_in_url"]), /^\/auth\/sign-in\?/);
      }
    });

    it("without an answer of the realm the old token serves while it lasts, then 503, and the session stays", async () => {
      const { realm, browser } = start();
      realm.life = 20;
      await browser.signIn();
      realm.refuse = null;
      assert.equal((await browser.send("/notes", DATA)).status, 200);
      realm.clock += 21;
      const r = await browser.send("/notes", DATA);
      await error(r, 503, "unavailable");
      assert.equal(r.headers.get("retry-after"), "5");
      realm.refuse = undefined;
      assert.equal((await browser.send("/notes", DATA)).status, 200);
      assert.doesNotMatch(realm.logs.join("\n"), /refresh-|eyJ/);
    });

    it("keys not available after a refresh: 503, and the new session is kept", async () => {
      const store = mode === "store" ? { store: memoryStore() } : {};
      const { realm, browser } = start(store);
      realm.life = 20;
      await browser.signIn();
      const restarted = new Browser(app(createSignIn(realm.options(store))), realm); // it has no keys yet
      restarted.cookies = browser.cookies;
      realm.jwksDown = true;
      realm.life = 300;
      await error(await restarted.send("/notes", DATA), 503, "unavailable");
      realm.jwksDown = false;
      assert.equal((await browser.send("/notes", DATA)).status, 200);
      assert.equal(realm.refreshes.length, 1);
    });

    it("a revoked token is refreshed once, and refused again it is signed out", async () => {
      const revocations = new Revocations();
      const { realm, browser } = start({ revocations });
      await browser.signIn();
      const at = (s: number) => new Date((realm.clock + s) * 1000).toISOString();
      revocations.add({ id: "1", user_id: "ana", not_before: at(0) });
      realm.clock += 10;
      assert.equal((await browser.send("/notes", DATA)).status, 200);
      assert.equal(realm.refreshes.length, 1);
      revocations.add({ id: "2", user_id: "ana", not_before: at(60) });
      realm.refuse = null; // no answer: a token that was refused does not serve meanwhile
      await error(await browser.send("/notes", DATA), 503, "unavailable");
      realm.refuse = undefined;
      await error(await browser.send("/notes", DATA), 401, "signed_out");
      assert.equal(realm.refreshes.length, 3);
      assert.equal(browser.cookies.size, 0);
    });

    it("a session is over after 12 hours, whatever its tokens say", async () => {
      const { realm, browser } = start();
      realm.life = 100_000;
      await browser.signIn();
      realm.clock += 43_199;
      assert.equal((await browser.send("/notes", DATA)).status, 200);
      realm.clock += 1;
      await error(await browser.send("/notes", DATA), 401, "signed_out");
    });

    it("switches, and a refused switch keeps the session", async () => {
      const { realm, browser } = start();
      await browser.signIn();
      const json = await browser.send("/auth/switch", { ...DATA, ...OWN }, { organisation: "beta" });
      assert.deepEqual(await json.json(), { organisation: BETA });
      const page = await browser.send("/auth/switch", { ...PAGE, ...OWN }, { organisation: "acme", return_to: "/x" });
      assert.equal(page.status, 303);
      assert.equal(page.headers.get("location"), "/x");
      await error(await browser.send("/auth/switch", { ...DATA, ...OWN }, { organisation: "gamma" }), 403, "not_a_member");
      await error(await browser.send("/auth/switch", { ...DATA, ...OWN }, { organisation: "No Such" }), 403, "not_a_member");
      const choose = await browser.send("/auth/switch", { ...DATA, ...OWN }, { organisation: "@choose", return_to: "//evil" });
      assert.deepEqual(await choose.json(), { redirect: "/auth/sign-in?organisation=%40choose&return_to=%2F" });
      realm.refuse = refusal("mfa_required");
      const up = await error(await browser.send("/auth/switch", { ...DATA, ...OWN }, { organisation: "beta" }), 401, "step_up_required");
      assert.equal(up["sign_in_url"], "/auth/sign-in?step_up=1&organisation=beta");
      realm.refuse = undefined;
      assert.equal(await (await browser.send("/notes")).text(), "ana@acme.test in acme");
      const list = (await (await browser.send("/auth/organisations", DATA)).json()) as { organisations: unknown[] };
      assert.deepEqual(list.organisations[1],
        { ...BETA, name: "beta", selectable: true, reason: null, requires_mfa: false, current: false });
      assert.match(realm.to("/v1/me/tenants")[0]!.headers.get("authorization")!, /^Bearer eyJ/);
    });

    it("signs out everywhere, with the browser when the realm does not take the call", async () => {
      const { realm, browser } = start({ afterSignOut: "/bye" });
      await browser.signIn();
      const old = browser.clone();
      const r = await browser.send("/auth/sign-out", { ...PAGE, ...OWN }, {});
      assert.equal(r.headers.get("location"), "/bye");
      assert.equal(realm.to("/logout")[0]!.form.get("refresh_token"), "refresh-2");
      assert.equal(browser.cookies.size, 0);
      if (mode === "store") await error(await old.send("/notes", DATA), 401, "signed_out");
      await browser.signIn();
      realm.failLogout = true;
      const j = (await (await browser.send("/auth/sign-out", { ...DATA, ...OWN }, {})).json()) as { redirect: string };
      const to = new URL(j.redirect);
      assert.equal(to.pathname, "/realms/matura/protocol/openid-connect/logout");
      assert.deepEqual(Object.fromEntries(to.searchParams), { client_id: "notes", post_logout_redirect_uri: `${APP}/bye` });
      assert.equal(browser.cookies.size, 0);
      assert.equal((await browser.send("/auth/sign-out", { ...PAGE, ...OWN }, {})).headers.get("location"), "/bye");
    });

    it('sign_out "app" revokes the refresh token only', async () => {
      const { realm, browser } = start({ signOut: "app" });
      await browser.signIn();
      await browser.send("/auth/sign-out", { ...PAGE, ...OWN }, {});
      assert.equal(realm.to("/logout").length, 0);
      assert.equal(realm.to("/revoke")[0]!.form.get("token"), "refresh-2");
      assert.equal(browser.cookies.size, 0);
    });
  });
}

describe("sign-in: cookies of one process", () => {
  it("a request with the cookie from before a switch does not run in the other organisation", async () => {
    const { realm, browser } = setup();
    realm.life = 40;
    await browser.signIn();
    const tab = browser.clone();
    await browser.send("/auth/switch", { ...DATA, ...OWN }, { organisation: "beta" });
    realm.clock += 11; // the tab's token is due
    await error(await tab.send("/notes", DATA), 401, "signed_out");
    assert.ok(tab.cookies.has(SESSION));
    assert.equal(await (await browser.send("/notes")).text(), "ana@acme.test in beta");
  });

  it("follows what was kept to the newest session", async () => {
    const { realm, browser } = setup();
    realm.life = 20;
    await browser.signIn();
    const tab = browser.clone();
    await browser.send("/notes"); // refreshed, for 20 seconds again
    realm.life = 300;
    await browser.send("/notes");
    assert.equal((await tab.send("/notes")).status, 200);
    assert.equal(realm.refreshes.length, 2);
    realm.clock += 200;
    assert.equal((await tab.send("/notes")).status, 200);
    assert.equal(realm.refreshes.length, 2);
  });

  it("a refresh token another process used: once to the same address, then signed out", async () => {
    const { realm, browser } = setup();
    realm.life = 20;
    await browser.signIn();
    realm.refuse = { status: 400, body: { error: "invalid_grant" } };
    await error(await browser.send("/notes?a=1", DATA), 401, "signed_out");
    assert.ok(browser.cookies.has(SESSION));
    const first = await browser.send("/notes?a=1");
    assert.equal(first.status, 303);
    assert.equal(first.headers.get("location"), "/notes?a=1");
    assert.match(first.headers.getSetCookie().join(), /^matura_retry_8000=1; Path=\/; Max-Age=5; HttpOnly; SameSite=Lax$/);
    assert.ok(browser.cookies.has(SESSION));
    const second = await browser.send("/notes?a=1");
    assert.equal(second.headers.get("location"), "/auth/sign-in?return_to=%2Fnotes%3Fa%3D1");
    assert.equal(browser.cookies.size, 0);
    assert.equal(realm.refreshes.length, 1, "the refused token is not sent again");
  });

  it("a sign-out that finds the token spent sends the browser to the realm", async () => {
    const { realm, browser } = setup();
    realm.life = 20;
    await browser.signIn();
    realm.refuse = { status: 400, body: { error: "invalid_grant" } };
    await browser.send("/notes", DATA);
    const r = await browser.send("/auth/sign-out", { ...PAGE, ...OWN }, {});
    assert.match(r.headers.get("location")!, /^https:\/\/id\.test\/realms\/matura\/protocol\/openid-connect\/logout\?/);
    assert.equal(realm.to("/logout").length, 0);
    assert.equal(browser.cookies.size, 0);
  });

  it("a request with the old cookie after the sign-out finds it", async () => {
    const { realm, browser } = setup();
    realm.life = 40;
    await browser.signIn();
    const tab = browser.clone();
    await browser.send("/auth/sign-out", { ...PAGE, ...OWN }, {});
    realm.clock += 11;
    await error(await tab.send("/notes", DATA), 401, "signed_out");
    assert.equal(tab.cookies.size, 0);
    assert.equal(realm.refreshes.length, 0);
  });

  it("an older secret opens, and the next change seals with the first", async () => {
    const { realm, browser } = setup({ sessionSecret: SECRET2 });
    realm.life = 40;
    await browser.signIn();
    const next = new Browser(app(createSignIn(realm.options({ sessionSecret: `${SECRET},${SECRET2}` }))), realm);
    next.cookies = browser.cookies;
    const before = next.cookies.get(SESSION)!;
    assert.equal((await next.send("/notes")).status, 200);
    assert.equal(next.cookies.get(SESSION), before);
    realm.clock += 15;
    assert.equal((await next.send("/notes")).status, 200);
    assert.notEqual(next.cookies.get(SESSION)!.split(".")[1], before.split(".")[1]);
  });

  it("cuts a long session into cookies and clears the parts it no longer needs", async () => {
    const { realm, browser } = setup();
    realm.claims = { padding: "x".repeat(3000) };
    await browser.signIn();
    assert.deepEqual([...browser.cookies.keys()].sort(), [`${SESSION}.0`, `${SESSION}.1`]);
    realm.claims = {};
    await browser.send("/auth/switch", { ...DATA, ...OWN }, { organisation: "beta" });
    assert.deepEqual([...browser.cookies.keys()], [SESSION]);
    realm.claims = { padding: "x".repeat(12_000) };
    const large = await browser.open("/auth/sign-in");
    await error(large, 500, "session_too_large");
    assert.equal(await (await browser.send("/notes")).text(), "ana@acme.test in beta", "the earlier session stays");
  });
});

describe("sign-in: callback", () => {
  const landing = async (browser: Browser, realm: Realm, query = "") =>
    realm.authorize((await browser.send(`/auth/sign-in${query}`)).headers.get("location")!).slice(APP.length);

  it("accepts only this browser's state, once, and this issuer's answer", async () => {
    const { realm, browser } = setup();
    const at = await landing(browser, realm);
    await error(await browser.clone().send(at.replace(/state=[^&]+/, "state=other")), 400, "state");
    const stranger = new Browser(browser.serve, realm);
    await error(await stranger.send(at), 400, "state");
    assert.equal((await browser.send(at)).status, 303);
    await error(await browser.send(at), 400, "state");
    for (const iss of ["https://other.example/realms/matura", ""]) {
      realm.iss = iss;
      await error(await browser.send(await landing(browser, realm)), 400, "state");
    }
    realm.iss = undefined;
    await error(await browser.send(`${await landing(browser, realm)}&iss=https://other.example`), 400, "state");
  });

  it("two tabs sign in, and a late one is refused", async () => {
    const { realm, browser } = setup();
    const [one, two] = [await landing(browser, realm, "?return_to=/one"), await landing(browser, realm, "?return_to=/two")];
    assert.equal((await browser.send(one)).headers.get("location"), "/one");
    realm.clock += 601;
    await error(await browser.send(two), 400, "state");
  });

  it("asks once more after mfa_required and session_expired, and not in a circle", async () => {
    const { realm, browser } = setup();
    const answer = async (at: string, description: string) => {
      const q = new URL(at, APP).searchParams;
      const back = new URLSearchParams({ state: q.get("state")!, iss: q.get("iss")!, error: "access_denied", error_description: description });
      return browser.send(`/auth/callback?${back}`);
    };
    for (const [description, asked, organisation, code] of [
      ["mfa_required", "acme", "acme", "step_up_failed"], ["session_expired", "@choose", null, "access_denied"],
    ] as const) {
      const again = await answer(await landing(browser, realm, `?organisation=${asked}`), description);
      assert.equal(again.status, 303);
      const at = realm.authorize(again.headers.get("location")!);
      const q = realm.requests.at(-1)!;
      assert.equal(q.get("matura_tenant"), organisation);
      assert.equal(q.get("acr_values"), description === "mfa_required" ? "2" : null);
      await error(await answer(at, description), 403, code);
    }
    const html = await (await answer(await landing(browser, realm), "<script>alert(1)</script>")).text();
    assert.doesNotMatch(html, /script/);
  });

  it("no organisation, no second factor, no refresh token, no answer", async () => {
    const { realm, browser } = setup();
    realm.noTenant = true;
    const none = await browser.open("/auth/sign-in");
    assert.match(await none.clone().text(), /https:\/\/matura\.test\/portal\//);
    await error(none, 403, "no_organisation");
    realm.noTenant = false;
    await error(await browser.open("/auth/sign-in?step_up=1"), 403, "step_up_failed");
    realm.refuse = { status: 200, body: { access_token: realm.accessToken() } };
    await error(await browser.open("/auth/sign-in"), 500, "sign_in_failed");
    realm.refuse = null;
    await error(await browser.open("/auth/sign-in"), 503, "unavailable");
    assert.ok(!browser.cookies.has(SESSION));
  });
});

describe("sign-in: routes of the app", () => {
  it("refuses requests from other sites that change something", async () => {
    const { browser } = setup();
    await browser.signIn();
    await error(await browser.send("/notes", { ...DATA, origin: "https://other.example" }, {}), 403, "cross_site");
    await error(await browser.send("/notes", DATA, {}), 403, "cross_site");
    assert.equal((await browser.send("/notes", { ...DATA, ...OWN }, {})).status, 200);
    assert.equal((await browser.send("/notes", { ...DATA, origin: "https://other.example" })).status, 200, "a GET changes nothing");
    // a post with an ended session is not sent on to sign-in: that would lose it
    browser.cookies.clear();
    await error(await browser.send("/notes", { ...PAGE, ...OWN }, {}), 401, "signed_out");
  });

  it("permission before step-up", async () => {
    const need = setup({}, { permission: "note.write", stepUp: true });
    await need.browser.signIn();
    const body = await error(await need.browser.send("/admin", DATA), 403, "forbidden");
    assert.equal(body["permission"], "note.write");
    assert.match(await (await need.browser.send("/admin")).text(), /You do not have the permission this needs/);
    need.realm.claims = { perms: ["*"] };
    await need.browser.signIn();
    const up = await error(await need.browser.send("/admin", DATA), 401, "step_up_required");
    assert.equal(up["sign_in_url"], `/auth/sign-in?step_up=1&organisation=${ACME.id}`);
    need.realm.mfa = true;
    assert.equal((await need.browser.open("/admin")).status, 200);
  });

  it("a bearer token is looked at alone, and only where the route says so", async () => {
    const open = setup({}, { bearer: true, permission: "note.read" });
    const bearer = (t: string) => ({ ...PAGE, authorization: `Bearer ${t}` });
    assert.equal((await open.browser.send("/api", bearer(open.realm.accessToken()), {})).status, 200, "no cross-site rule");
    await open.browser.signIn();
    const refused = await open.browser.send("/api", bearer("nonsense"));
    assert.match(refused.headers.get("www-authenticate")!, /^Bearer/);
    await error(refused, 401, "invalid_token");
    const none = open.realm.issuer.token({ perms: ["*"], now: open.realm.clock });
    assert.deepEqual(await error(await open.browser.send("/api", bearer(none)), 403, "no_organisation"), { error: "no_organisation" });
    const strong = setup({}, { bearer: true, stepUp: true });
    const weak = await strong.browser.send("/api", bearer(strong.realm.accessToken()));
    assert.equal(weak.headers.get("www-authenticate"), 'Bearer realm="matura", error="insufficient_user_authentication", acr_values="2"');
    assert.deepEqual(await error(weak, 401, "step_up_required"), { error: "step_up_required" });
    const shut = setup();
    await error(await shut.browser.send("/api", { ...DATA, authorization: `Bearer ${shut.realm.accessToken()}` }), 401, "signed_out");
  });

  it("perms_ref", async () => {
    const shut = setup({}, { permission: "note.read" });
    shut.realm.claims = { perms: undefined, perms_ref: "roles" };
    await shut.browser.signIn();
    const me = (await (await shut.browser.send("/auth/me", DATA)).json()) as Record<string, unknown>;
    assert.equal(me["permissions_ref"], true);
    assert.ok(!("permissions" in me));
    await error(await shut.browser.send("/auth/me?permission=note.read", DATA), 500, "permissions_not_expanded");
    await error(await shut.browser.send("/notes", DATA), 500, "permissions_not_expanded");

    let down = false;
    const rolePermissions = () => {
      if (down) throw new Error("no database");
      return ["note.read"];
    };
    const open = setup({ rolePermissions }, { permission: "note.read" });
    open.realm.claims = { perms: undefined, perms_ref: "roles" };
    await open.browser.signIn();
    assert.equal((await open.browser.send("/notes", DATA)).status, 200);
    const asked = (await (await open.browser.send("/auth/me?permission=note.read", DATA)).json()) as Record<string, unknown>;
    assert.deepEqual([asked["permissions_ref"], asked["permissions"], asked["allowed"]], [true, undefined, { "note.read": true }]);
    down = true;
    await error(await open.browser.send("/notes", DATA), 503, "unavailable");
    assert.ok(open.browser.cookies.has(SESSION));
  });

  it("a session shown as text or JSON holds no token", async () => {
    const { realm, kit, browser } = setup();
    await browser.signIn();
    const cookie = [...browser.cookies].map(([k, v]) => `${k}=${v}`).join("; ");
    const got = await kit.authenticate(new Request(`${APP}/notes`, { headers: { cookie } }));
    assert.ok(!(got instanceof Response));
    const { session } = got;
    assert.match(session.accessToken, /^eyJ/);
    assert.equal(session.expiresAt.getTime(), (realm.clock + 300) * 1000);
    assert.equal((await session.organisations()).length, 2);
    for (const shown of [String(session), inspect(session), JSON.stringify(session)]) {
      assert.doesNotMatch(shown, /eyJ|refresh-/);
      assert.match(shown, /ana/);
      assert.match(shown, /acme/);
    }
  });
});

describe("sign-in: the kit's own routes", () => {
  it("maturad does not answer: 503, also from a handler that asks for the organisations", async () => {
    const realm = new Realm();
    const kit = createSignIn(realm.options({ maturaUrl: "https://nowhere.test/none" }));
    const list = kit.withSession(async (_r, s) => Response.json(await s.organisations()));
    const browser = new Browser(async (r) => (await kit.handle(r)) ?? list(r, undefined), realm);
    await browser.signIn();
    realm.down = true;
    await error(await browser.send("/auth/organisations", DATA), 503, "unavailable");
    await error(await browser.send("/list", DATA), 503, "unavailable");
  });

  it("methods, other paths, too many permissions, no maturaUrl", async () => {
    const { kit, browser } = setup({ maturaUrl: "" });
    await browser.signIn();
    assert.equal(await kit.handle(new Request(`${APP}/authority`)), undefined);
    assert.equal(await kit.handle(new Request(`${APP}/auth/other`)), undefined);
    const r = await browser.send("/auth/sign-out");
    assert.equal(r.headers.get("allow"), "POST");
    await error(r, 405, "method_not_allowed");
    const many = Array.from({ length: 21 }, (_, i) => `permission=p${i}`).join("&");
    await error(await browser.send(`/auth/me?${many}`, DATA), 400, "too_many_permissions");
    await error(await browser.send("/auth/organisations", DATA), 404, "not_found");
    assert.equal(((await (await browser.send("/auth/me", DATA)).json()) as { portal_url: unknown }).portal_url, null);
    await error(await browser.send("/auth/sign-in?organisation=No%20Such"), 403, "not_a_member");
  });

  it("the realm behind another address", async () => {
    const { realm, browser } = setup({ internalIssuer: "http://keycloak:8080/realms/matura" });
    const start = await browser.send("/auth/sign-in");
    assert.match(start.headers.get("location")!, /^https:\/\/id\.test\/realms\/matura\//);
    await browser.signIn();
    await browser.send("/auth/sign-out", { ...PAGE, ...OWN }, {});
    assert.deepEqual([...new Set(realm.calls.map((c) => new URL(c.url).origin))], ["http://keycloak:8080"]);
    assert.equal(realm.to("/logout").length, 1);
  });

  it("discovery of another issuer is not used, and is read again", async () => {
    const realm = new Realm();
    const issuer = "https://id.test/realms/other";
    const browser = new Browser(app(createSignIn(realm.options({ issuer }))), realm);
    await error(await browser.send("/auth/sign-in"), 503, "unavailable");
    await error(await browser.send("/auth/sign-in"), 503, "unavailable");
    assert.equal(realm.to("openid-configuration").length, 2);
    assert.match(realm.logs[0]!, /issuer/);
  });

  it("the kit's own page for refusals", async () => {
    const { headers, cases } = JSON.parse(repoFile("docs/contract/signin-vectors.json")).error_page;
    const { browser } = setup({}, { permission: "note.nobody" });
    const shows = async (r: Response, code: string) => {
      for (const [k, v] of Object.entries(headers)) assert.equal(r.headers.get(k), v);
      assert.equal(await r.clone().text(), cases.find((c: { code: string }) => c.code === code).html);
    };
    const state = await browser.send("/auth/callback?state=<b>");
    await shows(state, "state");
    await error(state, 400, "state");
    await browser.signIn();
    const forbidden = await browser.send("/notes");
    await shows(forbidden, "forbidden");
    await error(forbidden, 403, "forbidden");
  });

  it("a page of the app's own for refusals", async () => {
    const { browser } = setup({
      errorPage: (code, page) => new Response(`<b>${code} ${page.chooseOrganisationUrl}</b>`, { headers: { "x-own": "1", "content-type": "text/html" } }),
    });
    const r = await browser.send("/auth/callback");
    assert.equal(r.headers.get("x-own"), "1");
    assert.equal(r.headers.get("x-frame-options"), "DENY");
    assert.equal(await r.clone().text(), "<b>state /auth/sign-in?organisation=%40choose</b>");
    await error(r, 400, "state");
  });

  it("an error page's own status stays, unless it is 200", async () => {
    const { browser } = setup({ errorPage: () => new Response("gone", { status: 410 }) });
    await error(await browser.send("/auth/callback", { ...PAGE }).then((r) => (r.headers.set("content-type", "text/html"), r)), 410, "state");
  });

  it("the form is urlencoded, and default ports do not count", async () => {
    const { realm, kit } = setup({ appUrl: "http://localhost:80" });
    const here = new Browser(app(kit), realm, "http://localhost");
    await here.signIn();
    const own = { ...DATA, origin: "http://localhost" };
    assert.equal((await here.send("/auth/switch", own, { organisation: "beta" })).status, 200);
    const cookie = [...here.cookies].map(([k, v]) => `${k}=${v}`).join("; ");
    const multipart = new FormData();
    multipart.set("organisation", "acme");
    for (const [body, type] of [[multipart, undefined], ['{"organisation":"acme"}', "application/json"]] as const) {
      const headers = { ...own, cookie, ...(type ? { "content-type": type } : {}) };
      const r = await kit.handle(new Request("http://localhost/auth/switch", { method: "POST", body, headers }));
      await error(r!, 403, "not_a_member");
    }
  });

  it("back-channel logout while the session is refreshed wins; without keys it is 503", async () => {
    const { realm, browser } = setup({ store: memoryStore() });
    realm.life = 20;
    await browser.signIn();
    const token = realm.issuer.signClaims({
      iss: realm.issuer.issuer, aud: "notes", iat: realm.clock, exp: realm.clock + 60, sid: realm.sessions[0]!.sid,
      events: { "http://schemas.openid.net/event/backchannel-logout": {} },
    });
    const post = (to: Browser) => to.send("/auth/backchannel-logout", {}, { logout_token: token });
    realm.delay = 60;
    const page = browser.send("/notes", DATA);
    while (!realm.refreshes.length) await new Promise((r) => setTimeout(r, 1));
    assert.equal((await post(new Browser(browser.serve, realm))).status, 200);
    await error(await page, 401, "signed_out");
    await error(await browser.send("/notes", DATA), 401, "signed_out");
    const down = setup({ store: memoryStore() });
    down.realm.jwksDown = true;
    await error(await post(down.browser), 503, "unavailable");
  });

  it("back-channel logout ends the sessions of that sign-in only", async () => {
    const { realm, browser } = setup({ store: memoryStore() });
    await browser.signIn();
    const other = await new Browser(browser.serve, realm).signIn();
    const logout = (claims: Record<string, unknown>) => realm.issuer.signClaims({
      iss: realm.issuer.issuer, aud: "notes", iat: realm.clock, exp: realm.clock + 60, typ: "Logout",
      events: { "http://schemas.openid.net/event/backchannel-logout": {} }, ...claims,
    }, { typ: "logout+jwt" });
    const post = (token: string) => new Browser(browser.serve, realm).send("/auth/backchannel-logout", {}, { logout_token: token });
    await error(await post(logout({})), 400, "invalid_token");
    await error(await post("nonsense"), 400, "invalid_token");
    assert.equal((await browser.send("/notes", DATA)).status, 200);
    assert.equal((await post(logout({ sid: realm.sessions[0]!.sid }))).status, 200);
    await error(await browser.send("/notes", DATA), 401, "signed_out");
    assert.equal((await other.send("/notes", DATA)).status, 200);
    const cookies = setup();
    await error(await cookies.browser.send("/auth/backchannel-logout", {}, { logout_token: "x" }), 404, "not_found");
  });

  it("a store that fails answers 503 and keeps the cookie", async () => {
    const memory = memoryStore();
    let down = false;
    const store: SessionStore = { ...memory, get: async (id) => {
      if (down) throw new Error("no database");
      return memory.get(id);
    } };
    const { browser } = setup({ store });
    await browser.signIn();
    down = true;
    await error(await browser.send("/notes", DATA), 503, "unavailable");
    assert.ok(browser.cookies.has(SESSION));
  });
});
