// SPDX-License-Identifier: Apache-2.0
// Keycloak and maturad for one app, over HTTP, for the tests of this example and of ../nextjs: whoever comes is
// `realm.person`, signed in at once.
import { createHash, randomUUID } from "node:crypto";
import { once } from "node:events";
import { createServer, request } from "node:http";
import { text } from "node:stream/consumers";

export const ACME = { id: "0192b7a4-6000-7000-8000-00000000000a", slug: "acme", name: "Acme" };
export const BETA = { id: "0192b7a4-6000-7000-8000-00000000000b", slug: "beta", name: "Beta <Ltd>" };
const organisation = (named) => [ACME, BETA].find((o) => o.id === named || o.slug === named);

/** `FakeIssuer` is the one of `@matura/sdk`. */
export async function startRealm(FakeIssuer, clientId, port = 0) {
  const sessions = new Map(); // by code or refresh token
  const realm = {
    /** Who signs in next. */
    person: { userId: "ada", email: "ada@example.test", name: "Ada" },
    /** What tokens allow, from the next one on. */
    perms: ["note.read"],
    /** Seconds an access token lives. */
    life: 300,
    /** Whether maturad answers. */
    listing: true,
    token: (org, s = { person: realm.person }) => issuer.token({
      ...s.person, tenantId: org.id, tenant: org.slug, perms: realm.perms, ttl: realm.life,
      extra: { acr: s.acr ?? "1", sid: s.sid ?? "s" },
    }),
    stop: () => {
      server.closeAllConnections();
      server.close();
    },
  };

  const answer = async (req) => {
    const { pathname, searchParams: q } = new URL(req.url, realm.url);
    if (pathname === "/.well-known/openid-configuration") {
      return { issuer: realm.url, authorization_endpoint: `${realm.url}/auth`, token_endpoint: `${realm.url}/token`,
        jwks_uri: `${realm.url}/certs`, end_session_endpoint: `${realm.url}/logout`, revocation_endpoint: `${realm.url}/revoke`,
        authorization_response_iss_parameter_supported: true };
    }
    if (pathname === "/certs") return issuer.jwks;
    if (pathname === "/auth") {
      const code = randomUUID();
      sessions.set(code, { person: realm.person, sid: code, acr: q.get("acr_values") ?? "1", challenge: q.get("code_challenge"),
        org: organisation(q.get("matura_tenant")) ?? ACME });
      return new URL(`${q.get("redirect_uri")}?${new URLSearchParams({ state: q.get("state"), code, iss: realm.url })}`);
    }
    if (pathname === "/token") {
      const form = new URLSearchParams(await text(req));
      const given = form.get("code") ?? form.get("refresh_token");
      const s = sessions.get(given);
      sessions.delete(given); // works once
      const verifier = form.get("code_verifier");
      if (!s || (verifier !== null && createHash("sha256").update(verifier).digest("base64url") !== s.challenge)) return 400;
      s.org = organisation(form.get("matura_tenant")) ?? s.org;
      const refresh_token = randomUUID();
      sessions.set(refresh_token, s);
      return { access_token: realm.token(s.org, s), refresh_token, refresh_expires_in: 1800 };
    }
    if (pathname === "/logout") return {};
    if (pathname === "/v1/me/tenants" && realm.listing) {
      return { items: [ACME, BETA].map((o) => ({ ...o, selectable: true, requires_mfa: false })) };
    }
    return pathname === "/v1/me/tenants" ? 502 : 404;
  };
  const server = createServer(async (req, res) => {
    const a = await answer(req);
    if (a instanceof URL) res.writeHead(302, { location: a.href }).end();
    else if (typeof a === "number") res.writeHead(a, { "content-type": "application/json" }).end('{"error":"invalid_grant"}');
    else res.writeHead(200, { "content-type": "application/json" }).end(JSON.stringify(a));
  });
  server.listen(port, "localhost");
  await once(server, "listening");
  realm.url = `http://localhost:${server.address().port}`;
  const issuer = new FakeIssuer({ issuer: realm.url, audience: clientId });
  return realm;
}

/** Keeps cookies and follows redirects, as a person's browser does. */
export class Browser {
  #cookies = new Map();
  constructor(app) {
    this.app = app;
  }

  /** The last answer: `status`, `at` (its path), `headers` and `body`. */
  async send(path, { method = "GET", headers = {}, body } = {}) {
    let url = new URL(path, this.app);
    for (let i = 0; i < 12; i++) {
      const own = url.origin === this.app;
      const cookie = own ? [...this.#cookies].map((c) => c.join("=")).join("; ") : "";
      // not fetch: it says of every request that no person opens the address
      const req = request(url, { method, headers: { ...headers, ...(cookie ? { cookie } : {}) } }).end(body);
      const [res] = await once(req, "response");
      for (const c of (own && res.headers["set-cookie"]) || []) {
        const [, name, value] = /^([^=]+)=([^;]*)/.exec(c);
        if (/max-age=0/i.test(c)) this.#cookies.delete(name);
        else this.#cookies.set(name, value);
      }
      const { location } = res.headers;
      const said = await text(res);
      if (!location) return { status: res.statusCode, at: url.pathname + url.search, headers: res.headers, body: said };
      url = new URL(location, url);
      [method, body] = ["GET"]; // also after a form
    }
    throw new Error("the redirects do not end");
  }

  open(path) {
    return this.send(path, { headers: { accept: "text/html" } });
  }

  post(path, form = {}, origin = this.app) {
    return this.send(path, { method: "POST", body: new URLSearchParams(form).toString(),
      headers: { accept: "text/html", "content-type": "application/x-www-form-urlencoded", origin } });
  }
}
