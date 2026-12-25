// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it, vi } from "vitest";
import { DevAuth, OidcAuth, RedirectingError, decodeJwt, safeReturnPath, type KeyValueStore, loadConfig } from "./auth";
import { ApiError } from "./api";
import { base64url, challengeFor, createPkce } from "./pkce";

class MemoryStore implements KeyValueStore {
  m = new Map<string, string>();
  getItem(k: string) {
    return this.m.get(k) ?? null;
  }
  setItem(k: string, v: string) {
    this.m.set(k, v);
  }
  removeItem(k: string) {
    this.m.delete(k);
  }
}

const issuer = "https://id.example/realms/matura";
const discovery = {
  authorization_endpoint: issuer + "/protocol/openid-connect/auth",
  token_endpoint: issuer + "/protocol/openid-connect/token",
  end_session_endpoint: issuer + "/protocol/openid-connect/logout",
};

function jwt(claims: Record<string, unknown>): string {
  const enc = (o: unknown) => base64url(new TextEncoder().encode(JSON.stringify(o)));
  return `${enc({ alg: "none" })}.${enc(claims)}.sig`;
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

function setup(tokenResponses: Array<Response | (() => Response)> = [], onSignOutFailed?: (retry: () => void) => void) {
  const storage = new MemoryStore();
  const navigate = vi.fn<(url: string) => void>();
  let clock = 1_000_000;
  const tokenBodies: URLSearchParams[] = [];
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (url.endsWith("/.well-known/openid-configuration")) return json(discovery);
    if (url === discovery.token_endpoint) {
      tokenBodies.push(new URLSearchParams(String(init?.body)));
      const next = tokenResponses.shift();
      if (!next) return json({ error: "invalid_grant" }, 400);
      return typeof next === "function" ? next() : next;
    }
    return new Response("not found", { status: 404 });
  });
  const auth = new OidcAuth(
    { auth: "oidc", issuer, client_id: "matura-console" },
    { fetch: fetch as typeof globalThis.fetch, storage, navigate, origin: "http://localhost:6001", basePath: "/portal", now: () => clock, onSignOutFailed },
  );
  return { auth, storage, navigate, fetch, tokenBodies, tick: (ms: number) => (clock += ms) };
}

async function signIn(s: ReturnType<typeof setup>) {
  await expect(s.auth.login("/portal/members")).rejects.toBeInstanceOf(RedirectingError);
  const url = new URL(s.navigate.mock.calls.at(-1)![0]);
  return s.auth.handleCallback(`?code=abc&state=${url.searchParams.get("state")}`);
}

it("leaves once when several requests need a sign-in, so that the state which comes back is the one kept", async () => {
  const s = setup();
  const asked = await Promise.allSettled([s.auth.accessToken(), s.auth.accessToken(), s.auth.accessToken()]);
  for (const a of asked) expect(a).toMatchObject({ status: "rejected", reason: expect.any(RedirectingError) as unknown });
  expect(s.navigate).toHaveBeenCalledOnce();
  s.tick(11_000); // the browser did not go: asked again, it is sent again
  await expect(s.auth.accessToken()).rejects.toBeInstanceOf(RedirectingError);
  expect(s.navigate).toHaveBeenCalledTimes(2);
});

describe("the language of the sign-in pages", () => {
  const asked = async (languages?: string[]) => {
    const navigate = vi.fn<(url: string) => void>();
    const auth = new OidcAuth(
      { auth: "oidc", issuer, client_id: "matura-console", languages },
      { fetch: (async () => json(discovery)) as unknown as typeof globalThis.fetch, storage: new MemoryStore(), navigate, origin: "http://localhost:6001", basePath: "/portal" },
    );
    await expect(auth.login("/portal/")).rejects.toBeInstanceOf(RedirectingError);
    return new URL(navigate.mock.calls[0]![0]).searchParams.get("ui_locales");
  };

  it("is asked for where there is a choice, English too: the browser may prefer another", async () => {
    expect(await asked()).toBeNull();
    expect(await asked(["en", "ja"])).toBe("en"); // i18n.test.ts asks for Japanese
  });
});

describe("PKCE", () => {
  it("matches the RFC 7636 appendix B example", async () => {
    expect(await challengeFor("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk")).toBe(
      "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
    );
  });

  it("creates a fresh verifier of valid length each time", async () => {
    const a = await createPkce();
    const b = await createPkce();
    expect(a.verifier).toMatch(/^[A-Za-z0-9_-]{43}$/);
    expect(a.verifier).not.toBe(b.verifier);
    expect(a.challenge).toBe(await challengeFor(a.verifier));
  });
});

describe("OidcAuth", () => {
  it("redirects with code, S256 challenge and state, keeping only the verifier in session storage", async () => {
    const s = setup();
    await expect(s.auth.login("/portal/members")).rejects.toBeInstanceOf(RedirectingError);
    const url = new URL(s.navigate.mock.calls[0][0]);
    expect(url.origin + url.pathname).toBe(discovery.authorization_endpoint);
    expect(url.searchParams.get("response_type")).toBe("code");
    expect(url.searchParams.get("client_id")).toBe("matura-console");
    expect(url.searchParams.get("redirect_uri")).toBe("http://localhost:6001/portal/callback");
    expect(url.searchParams.get("code_challenge_method")).toBe("S256");
    const saved = JSON.parse(s.storage.getItem("matura.portal.oidc")!);
    expect(url.searchParams.get("state")).toBe(saved.state);
    expect(url.searchParams.get("code_challenge")).toBe(await challengeFor(saved.verifier));
  });

  it("exchanges the code with the verifier and keeps tokens in memory only", async () => {
    const s = setup([json({ access_token: "at1", refresh_token: "rt1", id_token: jwt({ sub: "u1", email: "a@x.io" }), expires_in: 300 })]);
    expect(await signIn(s)).toBe("/portal/members");
    expect(s.tokenBodies[0].get("grant_type")).toBe("authorization_code");
    expect(s.tokenBodies[0].get("code_verifier")).toMatch(/^[A-Za-z0-9_-]{43}$/);
    // nothing of the sign-in stays but the provider's addresses
    expect([...s.storage.m.keys()]).toEqual(["matura.portal.discovery"]);
    expect([...s.storage.m.values()].join()).not.toMatch(/at1|rt1|eyJ/);
    expect(await s.auth.headers()).toEqual({ Authorization: "Bearer at1" });
    expect(s.auth.identity()).toMatchObject({ sub: "u1", email: "a@x.io" });
  });

  it("asks for the provider's addresses once per tab, and again for another issuer", async () => {
    const s = setup();
    await signIn(s).catch(() => {}); // no token reply: only the discovery matters here
    const asked = () => s.fetch.mock.calls.filter(([u]) => String(u).endsWith("openid-configuration")).length;
    expect(asked()).toBe(1);
    const again = (issuer: string) =>
      new OidcAuth({ auth: "oidc", issuer, client_id: "matura-console" }, { fetch: s.fetch as typeof globalThis.fetch, storage: s.storage, navigate: s.navigate, origin: "http://localhost:6001", basePath: "/portal" });
    await expect(again(issuer).login("/portal/")).rejects.toBeInstanceOf(RedirectingError);
    expect(asked()).toBe(1);
    await expect(again(issuer + "-other").login("/portal/")).rejects.toBeInstanceOf(RedirectingError);
    expect(asked()).toBe(2);
  });

  it("reads the configuration written into the page, else config.json", async () => {
    const written = { auth: "oidc", issuer, client_id: "matura-console", product: 'A "<B>"' };
    const doc = (content: string | null) => ({ querySelector: () => (content === null ? null : { getAttribute: () => content }) }) as unknown as Document;
    const doFetch = vi.fn(async () => json({ auth: "dev", issuer: "", client_id: "" }));
    expect(await loadConfig(doc(JSON.stringify(written)), doFetch as typeof fetch, "/portal")).toEqual(written);
    expect(doFetch).not.toHaveBeenCalled();
    for (const content of [null, "", "not json", "{}"]) expect((await loadConfig(doc(content), doFetch as typeof fetch, "/portal")).auth).toBe("dev");
    expect(doFetch).toHaveBeenCalledWith("/portal/config.json", { cache: "no-store" });
  });

  it("refuses a callback whose state does not match", async () => {
    const s = setup([json({ access_token: "at1", expires_in: 300 })]);
    await expect(s.auth.login("/portal/")).rejects.toBeInstanceOf(RedirectingError);
    await expect(s.auth.handleCallback("?code=abc&state=forged")).rejects.toThrow(/state/);
    expect(s.tokenBodies).toHaveLength(0);
  });

  it("reports an error returned by the identity provider", async () => {
    const s = setup();
    await expect(s.auth.handleCallback("?error=access_denied&error_description=Denied")).rejects.toThrow("Denied");
  });

  it("refreshes once for concurrent callers when the token is about to expire", async () => {
    const s = setup([
      json({ access_token: "at1", refresh_token: "rt1", expires_in: 60 }),
      json({ access_token: "at2", refresh_token: "rt2", expires_in: 300 }),
    ]);
    await signIn(s);
    s.tick(45_000); // inside the 30 s skew
    const [a, b] = await Promise.all([s.auth.accessToken(), s.auth.accessToken()]);
    expect([a, b]).toEqual(["at2", "at2"]);
    expect(s.tokenBodies).toHaveLength(2);
    expect(s.tokenBodies[1].get("grant_type")).toBe("refresh_token");
    expect(s.tokenBodies[1].get("refresh_token")).toBe("rt1");
  });

  it("signs in again silently when the refresh token is no longer accepted", async () => {
    const s = setup([json({ access_token: "at1", refresh_token: "rt1", expires_in: 60 })]);
    await signIn(s);
    s.tick(120_000);
    await expect(s.auth.accessToken()).rejects.toBeInstanceOf(RedirectingError);
    expect(s.navigate).toHaveBeenCalledTimes(2);
    expect(s.navigate.mock.calls[1][0]).toContain(discovery.authorization_endpoint);
  });

  it.each([
    ["no connection", () => { throw new TypeError("Failed to fetch"); }],
    ["a server error", () => new Response("bad gateway", { status: 502 })],
  ])("keeps the sign-in and the page when refreshing meets %s", async (_, fails) => {
    const s = setup([
      json({ access_token: "at1", refresh_token: "rt1", expires_in: 60 }),
      fails,
      json({ access_token: "at2", refresh_token: "rt2", expires_in: 300 }),
    ]);
    await signIn(s);
    s.tick(120_000);
    const err = await s.auth.accessToken().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 0, code: "network" });
    expect(s.navigate).toHaveBeenCalledTimes(1); // the sign-in only
    expect(await s.auth.accessToken()).toBe("at2");
    expect(s.tokenBodies.at(-1)!.get("refresh_token")).toBe("rt1");
  });

  it("says when signing out did not reach the identity provider, and tries again", async () => {
    const failed = vi.fn<(retry: () => void) => void>();
    const s = setup([json({ access_token: "at1", id_token: "idt", expires_in: 300 })], failed);
    await signIn(s);
    // a new page of the same tab, whose kept addresses are gone
    s.storage.removeItem("matura.portal.discovery");
    (s.auth as unknown as { endpoints: null }).endpoints = null;
    s.fetch.mockResolvedValueOnce(new Response("", { status: 503 }));
    s.auth.signOut();
    await vi.waitFor(() => expect(failed).toHaveBeenCalledOnce());
    expect(s.navigate).toHaveBeenCalledTimes(1);
    failed.mock.calls[0]![0]();
    await vi.waitFor(() => expect(s.navigate).toHaveBeenCalledTimes(2));
    const url = new URL(s.navigate.mock.calls[1]![0]);
    expect(url.href).toContain(discovery.end_session_endpoint);
    expect(url.searchParams.get("id_token_hint")).toBe("idt");
  });

  it("logs out through the end-session endpoint with the id token hint", async () => {
    const s = setup([json({ access_token: "at1", id_token: "idt", expires_in: 300 })]);
    await signIn(s);
    s.auth.signOut();
    await vi.waitFor(() => expect(s.navigate).toHaveBeenCalledTimes(2));
    const url = new URL(s.navigate.mock.calls[1][0]);
    expect(url.searchParams.get("id_token_hint")).toBe("idt");
    expect(url.searchParams.get("post_logout_redirect_uri")).toBe("http://localhost:6001/portal/");
  });
});

describe("safeReturnPath", () => {
  it("only follows paths inside the portal", () => {
    expect(safeReturnPath("/portal/members?x=1", "/portal")).toBe("/portal/members?x=1");
    expect(safeReturnPath("https://evil.example/", "/portal")).toBe("/portal/");
    expect(safeReturnPath("//evil.example/portal/", "/portal")).toBe("/portal/");
    expect(safeReturnPath("/portal/callback?code=1", "/portal")).toBe("/portal/");
    expect(safeReturnPath(undefined, "/portal")).toBe("/portal/");
  });
});

describe("decodeJwt", () => {
  it("reads claims and rejects garbage", () => {
    expect(decodeJwt(jwt({ sub: "x", name: "Zoë" }))).toEqual({ sub: "x", name: "Zoë" });
    expect(decodeJwt("nope")).toBeNull();
  });
});

describe("stepping up", () => {
  it("asks for a second factor and remembers having asked until sign-out", async () => {
    const s = setup([json({ access_token: jwt({ sub: "u" }), expires_in: 300 })]);
    await signIn(s);
    s.navigate.mockClear();
    expect(s.auth.steppedUp()).toBe(false);
    s.auth.stepUp();
    await vi.waitFor(() => expect(s.navigate).toHaveBeenCalledOnce());
    const url = new URL(s.navigate.mock.calls[0]![0]);
    expect(url.searchParams.get("acr_values")).toBe("2");
    expect(url.searchParams.get("prompt")).toBeNull();
    expect(s.auth.steppedUp()).toBe(true);
    s.auth.signOut();
    expect(s.auth.steppedUp()).toBe(false);
  });
});

describe("coming back after stepping up", () => {
  const ok = () => json({ access_token: jwt({ sub: "u" }), expires_in: 300 });
  const back = (s: ReturnType<typeof setup>) => s.auth.handleCallback(`?code=abc&state=${new URL(s.navigate.mock.calls.at(-1)![0]).searchParams.get("state")}`);

  it("remembers it for that sign-in only, not for a later one of the same tab", async () => {
    const s = setup([ok(), ok(), ok()]);
    await signIn(s);
    s.auth.stepUp();
    await vi.waitFor(() => expect(s.navigate).toHaveBeenCalledTimes(2));
    await back(s);
    expect(s.auth.steppedUp()).toBe(true);
    // asking for a second factor for something else is not the step-up either
    await expect(s.auth.login("/portal/account", { kc_action: "idp_link:google", acr_values: "2" })).rejects.toBeInstanceOf(RedirectingError);
    await back(s);
    expect(s.auth.steppedUp()).toBe(false);
  });
});

describe("DevAuth", () => {
  it("sends the X-Matura-Dev headers of the chosen identity", async () => {
    const storage = new MemoryStore();
    const auth = new DevAuth({ storage, navigate: vi.fn(), basePath: "/portal" });
    await expect(auth.headers()).rejects.toBeInstanceOf(RedirectingError);
    auth.signIn({ userId: "11111111-1111-1111-1111-111111111111", email: "o@x.io", name: "", operator: true });
    expect(await auth.headers()).toEqual({
      "X-Matura-Dev-User": "11111111-1111-1111-1111-111111111111",
      "X-Matura-Dev-Email": "o@x.io",
      "X-Matura-Dev-Operator": "true",
    });
  });
});

describe("signing in again after a 401", () => {
  const ok = () => json({ access_token: jwt({ sub: "u" }), expires_in: 300 });
  const state = (s: ReturnType<typeof setup>) => new URL(s.navigate.mock.calls.at(-1)![0]).searchParams.get("state");

  /** The same browser tab after the redirect: new memory, same session storage. */
  function reload(s: ReturnType<typeof setup>) {
    const next = setup([ok()]);
    next.storage.m = s.storage.m;
    return next;
  }

  it("redirects once, also when several requests fail together", async () => {
    const s = setup([ok()]);
    await signIn(s);
    s.navigate.mockClear();
    expect(s.auth.reauthenticate()).toBe(true);
    expect(s.auth.reauthenticate()).toBe(true);
    await vi.waitFor(() => expect(s.navigate).toHaveBeenCalledOnce());
  });

  it("does not redirect again when the new token is refused too", async () => {
    const first = setup([ok()]);
    await signIn(first);
    first.auth.reauthenticate();
    await vi.waitFor(() => expect(first.navigate).toHaveBeenCalledTimes(2));

    const second = reload(first);
    second.tick(5 * 60_000); // the user took their time at the identity provider
    await second.auth.handleCallback(`?code=abc&state=${state(first)}`);
    second.tick(1_000);
    expect(second.auth.reauthenticate()).toBe(false);
    expect(second.navigate).not.toHaveBeenCalled();
    expect(await second.auth.headers()).toHaveProperty("Authorization");
  });

  it("tries again later, and after signing out", async () => {
    const s = setup([ok()]);
    await signIn(s);
    s.auth.reauthenticate();
    await vi.waitFor(() => expect(s.navigate).toHaveBeenCalledTimes(2));
    const later = reload(s);
    later.tick(61_000);
    expect(later.auth.reauthenticate()).toBe(true);

    const out = reload(s);
    out.auth.signOut();
    expect(out.auth.reauthenticate()).toBe(true);
  });
});

describe("coming back from an action at the identity provider", () => {
  const good = () => json({ access_token: jwt({ sub: "u1" }), expires_in: 300 });

  async function goAndReturn(extra: Record<string, string>, answer: string, resume?: { unlink: string; sub: string }) {
    const s = setup([good()]);
    await expect(s.auth.login("/portal/account", extra, resume)).rejects.toBeInstanceOf(RedirectingError);
    const url = new URL(s.navigate.mock.calls.at(-1)![0]);
    const next = await s.auth.handleCallback(`?code=abc&state=${url.searchParams.get("state")}${answer}`);
    return { ...s, url, next };
  }

  it("asks for the action and tells how it ended, once, on an address without Keycloak's parameters", async () => {
    const s = await goAndReturn({ kc_action: "idp_link:google", max_age: "300" }, "&kc_action=idp_link&kc_action_status=cancelled");
    expect(s.url.searchParams.get("kc_action")).toBe("idp_link:google");
    expect(s.url.searchParams.get("max_age")).toBe("300");
    expect(s.next).toBe("/portal/account");
    expect(s.auth.returned()).toEqual({ action: "idp_link:google", status: "cancelled", resume: undefined });
    s.auth.returnHandled();
    expect(s.auth.returned()).toBeNull();
  });

  it("keeps what was to be done", async () => {
    const s = await goAndReturn({ max_age: "300" }, "", { unlink: "google", sub: "u1" });
    expect(s.auth.returned()).toEqual({ action: undefined, status: undefined, resume: { unlink: "google", sub: "u1" } });
  });

  it("believes no status it did not ask for, nor one it does not know", async () => {
    expect((await goAndReturn({}, "&kc_action_status=success")).auth.returned()).toBeNull();
    expect((await goAndReturn({ kc_action: "UPDATE_PASSWORD" }, "&kc_action_status=odd")).auth.returned()?.status).toBeUndefined();
  });
});
