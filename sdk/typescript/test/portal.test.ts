// SPDX-License-Identifier: Apache-2.0
// The portal entry against a stub identity provider and a stub Portal API, both on a local port.
import assert from "node:assert/strict";
import { createHash, generateKeyPairSync, randomUUID, sign, type KeyObject } from "node:crypto";
import { createServer, type IncomingMessage } from "node:http";
import type { AddressInfo } from "node:net";
import { after, before, beforeEach, describe, test } from "node:test";

import {
  PortalError, authorizationUrl, createPortal, exchangeCode, fetchApps, fetchOrganisation, refresh, verifyIdToken,
  type PortalBrowser, type PortalClientConfig, type PortalOptions,
} from "../src/portal.js";
import { repoFile } from "./helpers.js";

const CLIENT = "matura-portal-0190a000-0000-7000-8000-000000000001";
const PAGE = "http://localhost:8100/index.html";

interface Seen {
  method: string;
  path: string;
  authorization: string | undefined;
  body: string;
}

class Stub {
  origin = "";
  seen: Seen[] = [];
  keys = generateKeyPairSync("rsa", { modulusLength: 2048 });
  kid = "k1";
  /** code → what its authorisation request asked for */
  codes = new Map<string, URLSearchParams>();
  refreshTokens = new Set<string>();
  accessTokens = new Set<string>();
  /** a refusal every token request answers, as Matura's mapper makes it */
  refusal: string | null = null;
  tokenStatus: number | null = null;
  expiresIn = 300;
  idClaims: Record<string, unknown> = {};
  apiProblem: { status: number; type: string; detail: string } | null = null;
  discoveryIssuer: string | null = null;
  private server = createServer((req, res) => void this.handle(req).then(({ status, body }) => {
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(body));
  }));

  get issuer(): string {
    return `${this.origin}/realms/matura`;
  }

  async start(): Promise<void> {
    await new Promise<void>((ok) => this.server.listen(0, "127.0.0.1", ok));
    this.origin = `http://127.0.0.1:${(this.server.address() as AddressInfo).port}`;
  }

  stop(): void {
    this.server.close();
    this.server.closeAllConnections();
  }

  reset(): void {
    this.seen = [];
    this.refusal = null;
    this.tokenStatus = null;
    this.expiresIn = 300;
    this.idClaims = {};
    this.apiProblem = null;
    this.accessTokens.clear();
  }

  jwt(claims: Record<string, unknown>, key: KeyObject = this.keys.privateKey, header: object = {}): string {
    const part = (v: object) => Buffer.from(JSON.stringify(v)).toString("base64url");
    const head = `${part({ alg: "RS256", kid: this.kid, typ: "JWT", ...header })}.${part(claims)}`;
    return `${head}.${sign("sha256", Buffer.from(head), key).toString("base64url")}`;
  }

  idToken(extra: Record<string, unknown> = {}): string {
    const now = Math.floor(Date.now() / 1000);
    return this.jwt({
      iss: this.issuer, aud: CLIENT, azp: CLIENT, sub: "user-1", typ: "ID", iat: now, exp: now + 300,
      name: "Ann", email: "ann@example.test", ...this.idClaims, ...extra,
    });
  }

  /** What the authorisation endpoint does: remembers the request and answers the callback address. */
  authorize(address: string, extra: Record<string, string> = {}): string {
    const q = new URL(address).searchParams;
    const code = randomUUID();
    this.codes.set(code, q);
    const back = new URL(q.get("redirect_uri")!);
    back.search = new URLSearchParams({
      state: q.get("state")!, session_state: "s", iss: this.issuer, code, ...extra,
    }).toString();
    return back.href;
  }

  private async handle(req: IncomingMessage): Promise<{ status: number; body: unknown }> {
    const chunks: Buffer[] = [];
    for await (const c of req) chunks.push(c as Buffer);
    const seen: Seen = {
      method: req.method!, path: req.url!, authorization: req.headers.authorization, body: Buffer.concat(chunks).toString(),
    };
    this.seen.push(seen);
    const oidc = "/realms/matura/protocol/openid-connect";
    if (seen.path === "/realms/matura/.well-known/openid-configuration") {
      return { status: 200, body: {
        issuer: this.discoveryIssuer ?? this.issuer, authorization_endpoint: `${this.origin}${oidc}/auth`,
        token_endpoint: `${this.origin}${oidc}/token`, jwks_uri: `${this.origin}${oidc}/certs`,
        end_session_endpoint: `${this.origin}${oidc}/logout`,
      } };
    }
    if (seen.path === `${oidc}/certs`) {
      const jwk = this.keys.publicKey.export({ format: "jwk" });
      return { status: 200, body: { keys: [{ ...jwk, kid: this.kid, use: "sig", alg: "RS256" }] } };
    }
    if (seen.path === `${oidc}/token`) return this.token(new URLSearchParams(seen.body));
    if (seen.path.startsWith("/v1/portal/")) {
      if (this.apiProblem) {
        const { status, type, detail } = this.apiProblem;
        return { status, body: { type: `https://matura.dev/problems/${type}`, status, detail } };
      }
      if (!this.accessTokens.has(seen.authorization?.replace("Bearer ", "") ?? "")) {
        return { status: 401, body: { type: "https://matura.dev/problems/unauthenticated", detail: "invalid access token" } };
      }
      if (seen.path.endsWith("/apps")) {
        return { status: 200, body: { items: [{ app: "notes", name: "Notes", url: "https://notes.test/", roles: ["viewer"], state: "ready" }] } };
      }
      return { status: 200, body: {
        organisation: { id: "o", slug: "acme", name: "Acme", logo: null, accent: null, welcome: null, support_url: null },
        me: { id: "user-1", name: "Ann", email: "ann@example.test", tenant_role: "member" },
        portal: { mode: "external", url: PAGE }, links: { account: "a", organisations: "b" },
      } };
    }
    return { status: 404, body: {} };
  }

  private token(form: URLSearchParams): { status: number; body: unknown } {
    if (this.tokenStatus) return { status: this.tokenStatus, body: {} };
    if (this.refusal) return { status: 403, body: { error: "access_denied", error_description: this.refusal } };
    const invalid = { status: 400, body: { error: "invalid_grant", error_description: "Code not valid" } };
    let nonce: string | undefined;
    if (form.get("grant_type") === "authorization_code") {
      const asked = this.codes.get(form.get("code")!);
      this.codes.delete(form.get("code")!);
      const challenge = createHash("sha256").update(form.get("code_verifier") ?? "").digest("base64url");
      if (!asked || challenge !== asked.get("code_challenge") || form.get("redirect_uri") !== asked.get("redirect_uri")) {
        return invalid;
      }
      nonce = asked.get("nonce")!;
    } else if (!this.refreshTokens.delete(form.get("refresh_token")!)) { // single use
      return invalid;
    }
    const access = randomUUID();
    const next = randomUUID();
    this.accessTokens.add(access);
    this.refreshTokens.add(next);
    return { status: 200, body: {
      access_token: access, refresh_token: next, expires_in: this.expiresIn,
      id_token: this.idToken(nonce ? { nonce } : {}),
    } };
  }
}

function fakeBrowser(): PortalBrowser & { went: string[]; items: Map<string, string> } {
  const items = new Map<string, string>();
  const went: string[] = [];
  const location = { href: PAGE, assign: (url: string) => void went.push(url) };
  return {
    went, items, location,
    history: { state: null, replaceState: (_s, _u, url) => void (location.href = url) },
    storage: {
      getItem: (k) => items.get(k) ?? null, setItem: (k, v) => void items.set(k, v), removeItem: (k) => void items.delete(k),
    },
  };
}

const rejects = (promise: Promise<unknown>, code: string) =>
  assert.rejects(promise, (e: unknown) => e instanceof PortalError && e.code === code);

describe("portal", () => {
  const stub = new Stub();
  before(() => stub.start());
  after(() => stub.stop());
  beforeEach(() => stub.reset());

  const options = (browser: PortalBrowser, extra: Partial<PortalOptions> = {}): PortalOptions => ({
    matura: stub.origin + "/", issuer: stub.issuer, clientId: CLIENT, organisation: "acme", browser, ...extra,
  });

  async function signedIn(extra: Partial<PortalOptions> = {}) {
    const browser = fakeBrowser();
    const portal = createPortal(options(browser, extra));
    await portal.signIn();
    browser.location.href = stub.authorize(browser.went[0]!);
    assert.equal(await portal.handleCallback(), true);
    return { browser, portal };
  }

  const tokenRequests = () => stub.seen.filter((s) => s.path.endsWith("/token"));

  describe("in the browser", () => {
    test("signs in with PKCE, state and nonce, and reads the Portal API", async () => {
      const browser = fakeBrowser();
      const portal = createPortal(options(browser));
      assert.equal(await portal.handleCallback(), false);
      await portal.signIn({ acrValues: "2" });
      const auth = new URL(browser.went[0]!);
      assert.equal(auth.searchParams.get("client_id"), CLIENT);
      assert.equal(auth.searchParams.get("response_type"), "code");
      assert.equal(auth.searchParams.get("scope"), "openid");
      assert.equal(auth.searchParams.get("code_challenge_method"), "S256");
      assert.equal(auth.searchParams.get("redirect_uri"), PAGE);
      assert.equal(auth.searchParams.get("acr_values"), "2");
      assert.ok(auth.searchParams.get("state") && auth.searchParams.get("nonce"));

      browser.location.href = stub.authorize(auth.href) + "&tab=2";
      assert.equal(await portal.handleCallback(), true);
      assert.equal(browser.location.href, `${PAGE}?tab=2`, "the code leaves the address bar");
      assert.equal(browser.items.size, 0, "nothing of the sign-in is left in storage");
      assert.equal(portal.signedIn(), true);
      assert.equal(portal.user()?.sub, "user-1");
      assert.equal((await portal.organisation()).organisation.name, "Acme");
      assert.deepEqual((await portal.apps()).map((a) => a.app), ["notes"]);
    });

    test("keeps no token in storage and sends the access token to the Portal API only", async () => {
      const writes: string[] = [];
      const browser = fakeBrowser();
      const set = browser.storage.setItem;
      browser.storage.setItem = (k, v) => (writes.push(v), set(k, v));
      const portal = createPortal(options(browser));
      await portal.signIn();
      browser.location.href = stub.authorize(browser.went[0]!);
      await portal.handleCallback();
      await portal.apps();
      assert.ok(!writes.join().includes("access") && !writes.join().includes("eyJ"));
      for (const s of stub.seen) assert.equal(s.authorization !== undefined, s.path.startsWith("/v1/portal/"), s.path);
      assert.equal(tokenRequests()[0]!.body.includes("client_secret"), false);
    });

    test("refuses a callback with another state, a replay, and another issuer", async () => {
      const browser = fakeBrowser();
      const portal = createPortal(options(browser));
      await portal.signIn();
      const back = new URL(stub.authorize(browser.went[0]!));
      back.searchParams.set("state", "forged");
      browser.location.href = back.href;
      await rejects(portal.handleCallback(), "state_mismatch");
      assert.equal(tokenRequests().length, 0);

      await portal.signIn();
      browser.location.href = stub.authorize(browser.went[1]!, { iss: "https://elsewhere.test" });
      await rejects(portal.handleCallback(), "state_mismatch");

      await portal.signIn();
      const good = stub.authorize(browser.went[2]!);
      browser.location.href = good;
      assert.equal(await portal.handleCallback(), true);
      browser.location.href = good;
      await rejects(portal.handleCallback(), "state_mismatch");
    });

    test("refuses an ID token with another nonce, audience or type", async () => {
      for (const claims of [{ nonce: "other" }, { aud: "other", azp: "other" }, { typ: "Bearer" }, { exp: 1 }]) {
        const browser = fakeBrowser();
        const portal = createPortal(options(browser));
        await portal.signIn();
        const back = stub.authorize(browser.went[0]!);
        stub.idClaims = {};
        const original = stub.idToken.bind(stub);
        stub.idToken = (extra = {}) => original({ ...extra, ...claims });
        try {
          browser.location.href = back;
          await rejects(portal.handleCallback(), "invalid_id_token");
          assert.equal(portal.signedIn(), false);
        } finally {
          stub.idToken = original;
        }
      }
    });

    test("names Matura's refusals", async () => {
      for (const code of ["not_a_member", "mfa_required", "tenant_suspended", "portal_disconnected"]) {
        const browser = fakeBrowser();
        const portal = createPortal(options(browser));
        await portal.signIn();
        browser.location.href = stub.authorize(browser.went[0]!);
        stub.refusal = code;
        await rejects(portal.handleCallback(), code);
        assert.equal(browser.location.href, PAGE);
        stub.refusal = null;
      }
      const browser = fakeBrowser();
      const portal = createPortal(options(browser));
      await portal.signIn();
      const back = new URL(stub.authorize(browser.went[0]!));
      back.searchParams.delete("code");
      back.searchParams.set("error", "login_required");
      browser.location.href = back.href;
      await rejects(portal.handleCallback(), "login_required");
    });

    test("refreshes once for requests made together, before the token expires", async () => {
      let time = Date.now();
      const { portal } = await signedIn({ now: () => time });
      time += 280_000; // inside the last 30 seconds
      await Promise.all([portal.apps(), portal.organisation(), portal.apps()]);
      assert.equal(tokenRequests().length, 2);
      assert.match(tokenRequests()[1]!.body, /grant_type=refresh_token/);
    });

    test("refreshes and tries again after a 401, once", async () => {
      const { portal } = await signedIn();
      stub.accessTokens.clear();
      assert.equal((await portal.apps()).length, 1);
      assert.equal(tokenRequests().length, 2);
      stub.apiProblem = { status: 401, type: "unauthenticated", detail: "invalid access token" };
      await rejects(portal.apps(), "unauthenticated");
      assert.equal(tokenRequests().length, 3);
    });

    test("reports a problem of the Portal API by its type", async () => {
      const { portal } = await signedIn();
      stub.apiProblem = { status: 403, type: "tenant-suspended", detail: "this organisation is suspended" };
      await assert.rejects(portal.apps(), (e: unknown) =>
        e instanceof PortalError && e.code === "tenant-suspended" && e.status === 403 && e.message.includes("suspended"));
      stub.apiProblem = { status: 404, type: "not-found", detail: "not found" };
      await rejects(portal.organisation(), "not-found");
      assert.equal(portal.signedIn(), true);
    });

    test("ends the session when the refresh is refused, keeps it when the provider fails", async () => {
      let time = Date.now();
      const { portal } = await signedIn({ now: () => time });
      time += 300_000;
      stub.tokenStatus = 503;
      await assert.rejects(portal.apps(), PortalError);
      assert.equal(portal.signedIn(), true);
      stub.tokenStatus = null;
      stub.refusal = "not_a_member";
      await rejects(portal.apps(), "not_a_member");
      assert.equal(portal.signedIn(), false);
      await rejects(portal.apps(), "sign_in_required");

      stub.refusal = null;
      const again = await signedIn({ now: () => time });
      stub.refreshTokens.clear();
      time += 300_000;
      await rejects(again.portal.apps(), "sign_in_required");
    });

    test("signs out at the identity provider and stays signed out", async () => {
      let time = Date.now();
      const { browser, portal } = await signedIn({ now: () => time, postLogoutRedirectUri: PAGE });
      time += 300_000;
      const late = portal.apps();
      await portal.signOut();
      await rejects(late, "sign_in_required");
      assert.equal(portal.signedIn(), false);
      const out = new URL(browser.went.at(-1)!);
      assert.ok(out.pathname.endsWith("/logout"));
      assert.equal(out.searchParams.get("client_id"), CLIENT);
      assert.equal(out.searchParams.get("post_logout_redirect_uri"), PAGE);
      assert.ok(out.searchParams.get("id_token_hint"));
    });

    test("signs out without a token too, with no return address unless one is given", async () => {
      const browser = fakeBrowser();
      await createPortal(options(browser)).signOut();
      const out = new URL(browser.went[0]!);
      assert.equal(out.searchParams.get("id_token_hint"), null);
      assert.equal(out.searchParams.get("post_logout_redirect_uri"), null);
    });

    test("takes no secret and no unencrypted address", () => {
      const browser = fakeBrowser();
      for (const extra of [{ clientSecret: "x" }, { allowInsecureHttp: true }]) {
        assert.throws(() => createPortal({ ...options(browser), ...extra } as PortalOptions), TypeError);
      }
      for (const matura of ["http://matura.example.com", "matura.example.com", "https://u:p@matura.example.com",
        "https://matura.example.com/?a=1", "javascript:alert(1)"]) {
        assert.throws(() => createPortal({ ...options(browser), matura }), TypeError, matura);
      }
      assert.throws(() => createPortal({ ...options(browser), issuer: "http://id.example.com/realms/matura" }), TypeError);
      for (const local of ["http://localhost:6001", "http://[::1]:6001", "http://www.localhost"]) {
        createPortal({ ...options(browser), matura: local });
      }
    });

    test("refuses a discovery document of another issuer", async () => {
      stub.discoveryIssuer = "https://elsewhere.test";
      try {
        const browser = fakeBrowser();
        // an issuer of its own, so that nothing is cached for it
        const portal = createPortal(options(browser, {
          issuer: stub.issuer + "-b",
          fetch: (input, init) => fetch(String(input).replace("matura-b/", "matura/"), init),
        }));
        await rejects(portal.signIn(), "invalid_response");
        assert.equal(browser.went.length, 0);
      } finally {
        stub.discoveryIssuer = null;
      }
    });

    test("follows no redirect and sends no cookie", async () => {
      const inits: RequestInit[] = [];
      const { portal } = await signedIn({ fetch: (input, init) => (inits.push(init!), fetch(input, init)) });
      await portal.apps();
      assert.ok(inits.length >= 2);
      for (const init of inits) assert.deepEqual([init.redirect, init.credentials], ["error", "omit"]);
    });
  });

  describe("on a server", () => {
    const config = (): PortalClientConfig => ({ issuer: stub.issuer, clientId: CLIENT, clientSecret: "s3cr3t:+ x" });
    const redirectUri = "https://portal.test/auth/callback";

    async function exchange() {
      const asked = await authorizationUrl(config(), { redirectUri });
      const back = new URL(stub.authorize(asked.url));
      return { asked, callbackUrl: back.pathname + back.search };
    }

    test("signs in, refreshes and reads the Portal API", async () => {
      const { asked, callbackUrl } = await exchange();
      const tokens = await exchangeCode(config(), { ...asked, callbackUrl, redirectUri });
      assert.equal(tokens.claims.sub, "user-1");
      const sent = tokenRequests()[0]!;
      assert.equal(sent.authorization,
        "Basic " + Buffer.from(`${CLIENT}:${encodeURIComponent("s3cr3t:+ x")}`).toString("base64"));
      assert.ok(!sent.body.includes("s3cr3t"));
      const api = { matura: stub.origin, organisation: "acme" };
      assert.equal((await fetchOrganisation(api, tokens.accessToken)).me.tenant_role, "member");
      assert.equal((await fetchApps(api, tokens.accessToken)).length, 1);
      for (const s of stub.seen.filter((x) => x.path.startsWith("/v1/"))) {
        assert.equal(s.authorization, `Bearer ${tokens.accessToken}`);
      }
      const next = await refresh(config(), tokens);
      assert.notEqual(next.refreshToken, tokens.refreshToken);
      await rejects(refresh(config(), tokens), "invalid_grant"); // single use
      stub.idClaims = { sub: "user-2" };
      await rejects(refresh(config(), next), "invalid_id_token");
    });

    test("refuses a callback without the state and nonce that were kept", async () => {
      const { asked, callbackUrl } = await exchange();
      await rejects(exchangeCode(config(), { ...asked, callbackUrl, redirectUri, state: "" }), "state_mismatch");
      await rejects(exchangeCode(config(), { ...asked, callbackUrl, redirectUri, state: "x" }), "state_mismatch");
      await rejects(exchangeCode(config(), { ...asked, callbackUrl, redirectUri, nonce: "x" }), "invalid_id_token");
    });

    test("verifies the ID token's signature", async () => {
      const good = stub.idToken({ nonce: "n" });
      assert.equal((await verifyIdToken(config(), good, { nonce: "n" })).sub, "user-1");
      const [head, , signature] = good.split(".");
      const other = Buffer.from(JSON.stringify({ ...JSON.parse(Buffer.from(good.split(".")[1]!, "base64url").toString()), sub: "x" }))
        .toString("base64url");
      await rejects(verifyIdToken(config(), `${head}.${other}.${signature}`), "invalid_id_token");
      const claims = JSON.parse(Buffer.from(good.split(".")[1]!, "base64url").toString()) as Record<string, unknown>;
      const stranger = generateKeyPairSync("rsa", { modulusLength: 2048 }).privateKey;
      await rejects(verifyIdToken(config(), stub.jwt(claims, stranger)), "invalid_id_token");
      await rejects(verifyIdToken(config(), stub.jwt(claims, stub.keys.privateKey, { kid: "unknown" })), "invalid_id_token");
      for (const alg of ["none", "HS256", "toString"]) {
        await rejects(verifyIdToken(config(), stub.jwt(claims, stub.keys.privateKey, { alg })), "invalid_id_token");
      }
      await rejects(verifyIdToken(config(), good, { nonce: "m" }), "invalid_id_token");
      await rejects(verifyIdToken({ ...config(), clientId: "other" }, good), "invalid_id_token");
      await rejects(verifyIdToken(config(), "not-a-token"), "invalid_id_token");
    });

    test("uses http beyond this machine only when asked to, and never a secret in a page", async () => {
      await assert.rejects(fetchApps({ matura: "http://matura.internal", organisation: "acme" }, "t"), TypeError);
      await rejects(fetchApps({
        matura: "http://matura.internal", organisation: "acme", allowInsecureHttp: true,
        fetch: () => Promise.reject(new Error("offline")),
      }, "t"), "network");
      await assert.rejects(fetchApps({ matura: stub.origin, organisation: "../v1/me" }, "t"), TypeError);
      const g = globalThis as { document?: unknown };
      g.document = {};
      try {
        await assert.rejects(authorizationUrl(config(), { redirectUri }), /server code/);
      } finally {
        delete g.document;
      }
    });
  });

  test("the entry imports nothing, so a browser can load it", () => {
    const built = repoFile("sdk/typescript/build-test/src/portal.js");
    assert.doesNotMatch(built, /^\s*(import|export\s+.*\sfrom)\b/m);
    assert.doesNotMatch(built, /\bimport\(|\brequire\(|\bBuffer\b|\bprocess\./);
  });
});
