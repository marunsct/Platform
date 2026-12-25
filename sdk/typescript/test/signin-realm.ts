// SPDX-License-Identifier: Apache-2.0
// A realm and maturad behind a `fetch`, and a browser that keeps cookies, for the sign-in kit's tests.

import { FakeIssuer } from "../src/index.js";
import type { SignIn, SignInOptions } from "../src/signin/index.js";

export const SECRET = Buffer.alloc(32, 7).toString("base64");
export const SECRET2 = Buffer.alloc(32, 9).toString("base64");
export const APP = "http://localhost:8000";
export const ACME = { id: "0192b7a4-6000-7000-8000-000000000001", slug: "acme" };
export const BETA = { id: "0192b7a4-6000-7000-8000-000000000002", slug: "beta" };

const issuer = new FakeIssuer({ issuer: "https://id.test/realms/matura", audience: "notes" });

interface RealmSession {
  sid: string;
  org: { id: string; slug: string } | null;
  acr: string;
  rt: string;
  challenge: string;
}

type Call = { url: string; form: URLSearchParams; headers: Headers };

export class Realm {
  clock = Math.trunc(Date.now() / 1000);
  readonly issuer = issuer;
  /** Life of the tokens given out, in seconds. */
  life = 300;
  claims: Record<string, unknown> = {};
  /** Answers the next token requests instead of the realm: status and body, or null for no answer. */
  refuse: { status: number; body: unknown } | null | undefined;
  /** Sent in place of iss; "" none. */
  iss: string | undefined;
  mfa = false;
  noTenant = false;
  delay = 0;
  failLogout = false;
  down = false;
  jwksDown = false;
  readonly calls: Call[] = [];
  readonly requests: URLSearchParams[] = [];
  readonly logs: string[] = [];
  private n = 0;
  private readonly codes = new Map<string, RealmSession>();
  readonly sessions: RealmSession[] = [];

  options(extra: Partial<SignInOptions> = {}): SignInOptions {
    return {
      issuer: issuer.issuer, clientId: "notes", clientSecret: "s3cret", appUrl: APP, sessionSecret: SECRET,
      maturaUrl: "https://matura.test", fetch: this.fetch, now: () => this.clock, log: (m) => this.logs.push(m), ...extra,
    };
  }

  to(name: string): Call[] {
    return this.calls.filter((c) => c.url.endsWith(name));
  }

  get refreshes(): Call[] {
    return this.to("/token").filter((c) => c.form.get("grant_type") === "refresh_token");
  }

  readonly fetch = (async (input: string | URL | Request, init: RequestInit = {}) => {
    const url = String(input);
    const form = new URLSearchParams(init.body ? String(init.body) : "");
    this.calls.push({ url, form, headers: new Headers(init.headers) });
    if (this.down) throw new TypeError("fetch failed");
    const json = (body: unknown, status = 200) => Response.json(body, { status });
    if (url.endsWith("/.well-known/openid-configuration")) {
      const at = `${issuer.issuer}/protocol/openid-connect`;
      return json({
        issuer: issuer.issuer, authorization_endpoint: `${at}/auth`, token_endpoint: `${at}/token`, jwks_uri: `${at}/certs`,
        end_session_endpoint: `${at}/logout`, revocation_endpoint: `${at}/revoke`,
        authorization_response_iss_parameter_supported: true,
      });
    }
    if (url.endsWith("/certs")) return this.jwksDown ? json({}, 500) : json(issuer.jwks);
    if (url.endsWith("/logout")) return new Response(null, { status: this.failLogout ? 400 : 204 });
    if (url.endsWith("/revoke")) return new Response(null, { status: 200 });
    if (url.endsWith("/v1/me/tenants")) {
      return json({ items: [ACME, BETA].map((o) => ({ ...o, name: o.slug, selectable: true, requires_mfa: false, plan: "x" })) });
    }
    if (url.endsWith("/token")) return this.token(form);
    throw new Error(`no such address: ${url}`);
  }) as typeof fetch;

  private async token(form: URLSearchParams): Promise<Response> {
    if (this.delay) await new Promise((r) => setTimeout(r, this.delay));
    if (this.refuse === null) throw new TypeError("fetch failed");
    if (this.refuse) return Response.json(this.refuse.body, { status: this.refuse.status });
    let s: RealmSession | undefined;
    if (form.get("grant_type") === "authorization_code") {
      s = this.codes.get(form.get("code") ?? "");
      this.codes.delete(form.get("code") ?? "");
      const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(form.get("code_verifier") ?? ""));
      if (s && Buffer.from(digest).toString("base64url") !== s.challenge) s = undefined;
    } else {
      s = this.sessions.find((x) => x.rt === form.get("refresh_token"));
      const named = form.get("matura_tenant");
      if (s && named) {
        const org = [ACME, BETA].find((o) => o.id === named || o.slug === named);
        if (!org) return Response.json({ error: "access_denied", error_description: "not_a_member" }, { status: 403 });
        s.org = org;
      }
    }
    if (!s) return Response.json({ error: "invalid_grant" }, { status: 400 });
    s.rt = `refresh-${++this.n}`;
    return Response.json({
      access_token: this.accessToken(s.org, { acr: s.acr, sid: s.sid }), refresh_token: s.rt, refresh_expires_in: 1800,
    });
  }

  accessToken(org: RealmSession["org"] = ACME, extra: Record<string, unknown> = {}): string {
    return issuer.token({
      userId: "ana", email: "ana@acme.test", name: "Ana", now: this.clock, ttl: this.life, perms: ["note.read"], roles: ["editor"],
      ...(org ? { tenantId: org.id, tenant: org.slug } : {}), extra: { ...extra, ...this.claims },
    });
  }

  /** What the realm answers an authorisation request with: the callback's address. */
  authorize(location: string): string {
    const q = new URL(location).searchParams;
    this.requests.push(q);
    const named = q.get("matura_tenant");
    const org = this.noTenant ? null : ([ACME, BETA].find((o) => o.id === named || o.slug === named) ?? ACME);
    const s: RealmSession = {
      sid: `sid-${++this.n}`, org, acr: q.get("acr_values") === "2" && this.mfa ? "2" : "1", rt: "",
      challenge: q.get("code_challenge") ?? "",
    };
    this.sessions.push(s);
    const code = `code-${this.n}`;
    this.codes.set(code, s);
    const back = new URLSearchParams({ state: q.get("state") ?? "", code });
    if (this.iss !== "") back.set("iss", this.iss ?? issuer.issuer);
    return `${q.get("redirect_uri")}?${back}`;
  }
}

export const PAGE = { accept: "text/html,*/*;q=0.8", "sec-fetch-mode": "navigate" };
export const DATA = { accept: "application/json" };
export const OWN = { origin: APP, "sec-fetch-site": "same-origin" };

type Serve = (request: Request) => Promise<Response>;

/** An app with the kit: its routes, and `page` behind `authenticate`. */
export function app(kit: SignIn, need = {}): Serve {
  const page = kit.withSession((_request, s) => new Response(`${s.principal.email} in ${s.principal.tenantSlug}`), need);
  return async (request) => (await kit.handle(request)) ?? page(request, undefined);
}

export class Browser {
  cookies = new Map<string, string>();
  constructor(readonly serve: Serve, readonly realm: Realm, readonly origin = APP) {}

  clone(): Browser {
    const b = new Browser(this.serve, this.realm, this.origin);
    b.cookies = new Map(this.cookies);
    return b;
  }

  async send(path: string, headers: Record<string, string> = PAGE, form?: Record<string, string>): Promise<Response> {
    const cookie = [...this.cookies].map(([k, v]) => `${k}=${v}`).join("; ");
    const r = await this.serve(new Request(new URL(path, this.origin), {
      ...(form ? { method: "POST", body: new URLSearchParams(form) } : {}),
      headers: { ...headers, ...(cookie ? { cookie } : {}) },
    }));
    for (const c of r.headers.getSetCookie()) {
      const [, name, value] = /^([^=]+)=([^;]*)/.exec(c)!;
      if (/Max-Age=0/.test(c)) this.cookies.delete(name!);
      else this.cookies.set(name!, value!);
    }
    return r;
  }

  /** Go to an address and follow redirects, through the realm too, to the last answer. */
  async open(path: string, headers = PAGE, until = /^$/): Promise<Response & { at?: string }> {
    let at = path;
    for (let i = 0; i < 12; i++) {
      const r = await this.send(at, headers);
      const to = r.headers.get("location");
      if (!to || until.test(at)) return Object.assign(r, { at });
      at = to.startsWith(issuer.issuer) ? this.realm.authorize(to) : to;
      if (at.startsWith(this.origin)) at = at.slice(this.origin.length);
    }
    throw new Error("the redirects do not end");
  }

  /** Sign in and stop at the callback's answer: no page has used the session yet. */
  async signIn(query = ""): Promise<this> {
    await this.open(`/auth/sign-in${query}`, PAGE, /^\/auth\/callback/);
    return this;
  }
}
