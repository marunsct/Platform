// SPDX-License-Identifier: Apache-2.0
/**
 * `@matura/sdk/portal`: a client for a portal an organisation builds itself (docs/spec/04-portal-api.md,
 * docs/guide/portals.md). A portal signs its members in through Matura and lists the apps each may open.
 *
 * - A portal that signs in from the browser (a public client): {@link createPortal}. Tokens stay in memory.
 * - A portal that signs in on its server (a confidential client): {@link authorizationUrl}, {@link exchangeCode},
 *   {@link refresh}, {@link verifyIdToken}, {@link fetchOrganisation}, {@link fetchApps}.
 *
 * This entry imports nothing, not even from Node.js: it runs in browsers and in Node.js 20+ (WebCrypto and `fetch`).
 * The access token is sent to the Matura API's address alone; the refresh token, the authorisation code and a client
 * secret to the identity provider's token endpoint alone. No request follows a redirect.
 */

/** Why a request failed. `code` is stable; the message is for a person. */
export class PortalError extends Error {
  /**
   * A refusal of the identity provider (`not_a_member`, `mfa_required`, `session_expired`, `tenant_suspended`,
   * `tenant_pending_deletion`, `portal_disconnected`, `user_inactive`, `invalid_grant`, …), a problem type of the
   * Portal API (`unauthenticated`, `not-found`, `tenant-suspended`, `ip-not-allowed`, …), or one of this library's:
   * `sign_in_required`, `state_mismatch`, `invalid_id_token`, `invalid_response`, `network`.
   */
  readonly code: string;
  /** The HTTP status of the answer; 0 when there was none. */
  readonly status: number;
  constructor(code: string, message: string, status = 0) {
    super(message);
    this.name = "PortalError";
    this.code = code;
    this.status = status;
  }
}

export type PortalTenantRole = "owner" | "admin" | "member";

/** `GET /v1/portal/{org}`. */
export interface PortalInfo {
  organisation: {
    id: string;
    slug: string;
    name: string;
    /** A `data:` URI (PNG, SVG or WebP): show it only in an `<img>`. */
    logo: string | null;
    /** `#rrggbb`. */
    accent: string | null;
    welcome: string | null;
    support_url: string | null;
  };
  me: { id: string; name: string | null; email: string | null; tenant_role: PortalTenantRole };
  portal: { mode: "builtin" | "external"; url: string };
  links: { account: string; organisations: string; manage?: string };
}

/** An item of `GET /v1/portal/{org}/apps`. */
export interface PortalApp {
  app: string;
  name: string;
  description?: string;
  icon?: string;
  /** Absent while the app is being set up. */
  url?: string;
  roles: string[];
  state: "ready" | "setting-up";
}

/** The claims of a checked ID token. */
export interface PortalIdClaims {
  iss: string;
  sub: string;
  aud: string | string[];
  exp: number;
  iat: number;
  nonce?: string;
  email?: string;
  name?: string;
  [claim: string]: unknown;
}

export interface PortalTokens {
  /** For the Portal API only: Matura refuses it on every other route. */
  accessToken: string;
  /** Single use: each refresh answers a new one. */
  refreshToken?: string;
  idToken: string;
  /** When the access token expires, in Unix milliseconds. */
  expiresAt: number;
  claims: PortalIdClaims;
}

interface Common {
  fetch?: typeof fetch;
  now?: () => number;
}

/** The portal's registration as a client of the identity provider. */
export interface PortalClientConfig extends Common {
  /** The identity provider's issuer, as the portal's settings show it. */
  issuer: string;
  clientId: string;
  /** A confidential client's secret. Server code only: it is refused where there is a `document`. */
  clientSecret?: string;
  /**
   * Server code only: allow `http` to a host that is not this machine's own name, for example a container network.
   * Tokens then travel unencrypted on that network.
   */
  allowInsecureHttp?: boolean;
}

/** Where the Portal API is, and for which organisation. */
export interface PortalApiConfig extends Common {
  /** Matura's address, for example `https://matura.example.com`. */
  matura: string;
  /** The organisation's address name (or id). */
  organisation: string;
  /** As {@link PortalClientConfig.allowInsecureHttp}. */
  allowInsecureHttp?: boolean;
}

export interface SignInOptions {
  /** `"2"` asks for a second factor: use it after `mfa_required`. */
  acrValues?: string;
  /** `"login"` asks the person to sign in again. */
  prompt?: "login" | "none";
}

/** What {@link authorizationUrl} made; keep all but `url` until the callback, where only this browser can reach them. */
export interface AuthorizationRequest {
  url: string;
  state: string;
  nonce: string;
  codeVerifier: string;
}

const TIMEOUT_MS = 10_000;
const SKEW_MS = 30_000;
const LEEWAY_S = 30;
const KEYS_TTL_MS = 300_000;
const KEYS_RETRY_MS = 10_000;

// --- addresses ----------------------------------------------------------------------------------------------------

function isLocal(host: string): boolean {
  return host === "localhost" || host === "127.0.0.1" || host === "[::1]" || host.endsWith(".localhost");
}

function secureUrl(what: string, raw: unknown, insecure = false): URL {
  let u: URL;
  try {
    u = new URL(String(raw));
  } catch {
    throw new TypeError(`${what} must be an absolute address`);
  }
  const http = u.protocol === "http:" && (insecure || isLocal(u.hostname));
  if (!(u.protocol === "https:" || http) || u.username || u.password) {
    throw new TypeError(`${what} must use https (http only for localhost, 127.0.0.1, [::1] and names ending in .localhost) `
      + "and hold no user name");
  }
  return u;
}

function baseAddress(what: string, raw: string, insecure?: boolean): string {
  const u = secureUrl(what, raw, insecure);
  if (u.search || u.hash) throw new TypeError(`${what} must have no query or fragment`);
  return u.href.replace(/\/+$/, "");
}

// --- requests -----------------------------------------------------------------------------------------------------

async function request(config: Common, url: string, init: RequestInit): Promise<{ status: number; body: unknown }> {
  const doFetch = config.fetch ?? globalThis.fetch;
  let res: Response;
  let text: string;
  try {
    // `cache` is the browser's; Node's types do not name it
    const options = {
      ...init, redirect: "error" as const, credentials: "omit" as const, cache: "no-store",
      signal: AbortSignal.timeout(TIMEOUT_MS),
    };
    res = await doFetch(url, options as RequestInit);
    text = await res.text();
  } catch {
    // a browser says no more than this, also when an answer carries no CORS header
    throw new PortalError("network", `no readable answer from ${new URL(url).origin}`);
  }
  let body: unknown;
  try {
    body = JSON.parse(text);
  } catch {
    body = undefined;
  }
  return { status: res.status, body };
}

function record(value: unknown): Record<string, unknown> {
  return typeof value === "object" && value !== null ? (value as Record<string, unknown>) : {};
}

/** The code of an OAuth error: Matura's refusals are `access_denied` with the code as the description. */
function oauthError(error: string, description: string, status: number): PortalError {
  const code = /^[a-z]+(_[a-z]+)+$/.test(description) ? description : error || "invalid_response";
  return new PortalError(code, `the identity provider refused: ${description || error || `HTTP ${status}`}`, status);
}

interface Discovery {
  authorization_endpoint: string;
  token_endpoint: string;
  jwks_uri: string;
  end_session_endpoint?: string;
}

const discoveries = new Map<string, Discovery>(); // successful ones only

async function discover(config: PortalClientConfig): Promise<Discovery> {
  secureUrl("issuer", config.issuer, config.allowInsecureHttp);
  const known = discoveries.get(config.issuer);
  if (known) return known;
  const url = config.issuer.replace(/\/+$/, "") + "/.well-known/openid-configuration";
  const { status, body } = await request(config, url, {});
  const d = record(body);
  if (status !== 200 || d.issuer !== config.issuer) {
    throw new PortalError("invalid_response", "the issuer's discovery document is missing or names another issuer", status);
  }
  for (const name of ["authorization_endpoint", "token_endpoint", "jwks_uri", "end_session_endpoint"]) {
    if (name === "end_session_endpoint" && d[name] === undefined) continue;
    secureUrl(name, d[name], config.allowInsecureHttp);
  }
  const out = d as unknown as Discovery;
  discoveries.set(config.issuer, out);
  return out;
}

// --- encoding -----------------------------------------------------------------------------------------------------

function base64url(bytes: Uint8Array): string {
  return btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function fromBase64url(text: string) {
  const b64 = text.replace(/-/g, "+").replace(/_/g, "/").padEnd(Math.ceil(text.length / 4) * 4, "=");
  return Uint8Array.from(atob(b64), (c) => c.charCodeAt(0));
}

function jsonPart(part: string): Record<string, unknown> {
  return record(JSON.parse(new TextDecoder().decode(fromBase64url(part))));
}

function random(): string {
  return base64url(crypto.getRandomValues(new Uint8Array(32)));
}

// --- the authorisation code flow ----------------------------------------------------------------------------------

function refuseSecretInBrowser(config: PortalClientConfig): void {
  const page = (globalThis as { document?: unknown }).document !== undefined;
  if (page && (config.clientSecret !== undefined || config.allowInsecureHttp)) {
    throw new TypeError("clientSecret and allowInsecureHttp are for server code: a browser portal uses createPortal "
      + "with a public client");
  }
}

/** The address to send the browser to for sign-in: authorisation code with PKCE (S256), `state` and `nonce`. */
export async function authorizationUrl(
  config: PortalClientConfig, options: SignInOptions & { redirectUri: string },
): Promise<AuthorizationRequest> {
  refuseSecretInBrowser(config);
  const d = await discover(config);
  const [state, nonce, codeVerifier] = [random(), random(), random()];
  const challenge = base64url(new Uint8Array(
    await crypto.subtle.digest("SHA-256", new TextEncoder().encode(codeVerifier))));
  const url = new URL(d.authorization_endpoint);
  const params: Record<string, string | undefined> = {
    response_type: "code", client_id: config.clientId, redirect_uri: options.redirectUri, scope: "openid", state, nonce,
    code_challenge: challenge, code_challenge_method: "S256", acr_values: options.acrValues, prompt: options.prompt,
  };
  for (const [k, v] of Object.entries(params)) if (v !== undefined) url.searchParams.set(k, v);
  return { url: url.href, state, nonce, codeVerifier };
}

/** The authorisation code of a callback address, after its `state` and issuer were checked. */
function callbackCode(issuer: string, callbackUrl: string, state: string): string {
  const q = new URL(callbackUrl, "http://localhost").searchParams;
  if (!state || q.get("state") !== state) {
    throw new PortalError("state_mismatch", "this is not the answer to the sign-in that was started here; sign in again");
  }
  const iss = q.get("iss");
  if (iss !== null && iss !== issuer) {
    throw new PortalError("state_mismatch", "the answer comes from another issuer");
  }
  const error = q.get("error");
  if (error) throw oauthError(error, q.get("error_description") ?? "", 0);
  const code = q.get("code");
  if (!code) throw new PortalError("invalid_response", "the callback address holds no authorisation code");
  return code;
}

interface TokenAnswer {
  accessToken: string;
  refreshToken?: string;
  idToken?: string;
  expiresAt: number;
}

async function tokenRequest(config: PortalClientConfig, form: Record<string, string>): Promise<TokenAnswer> {
  refuseSecretInBrowser(config);
  const d = await discover(config);
  const headers: Record<string, string> = { "Content-Type": "application/x-www-form-urlencoded" };
  const body = new URLSearchParams({ client_id: config.clientId, ...form });
  if (config.clientSecret !== undefined) {
    const pair = `${encodeURIComponent(config.clientId)}:${encodeURIComponent(config.clientSecret)}`;
    headers.Authorization = "Basic " + btoa(pair);
  }
  const now = (config.now ?? Date.now)();
  const res = await request(config, d.token_endpoint, { method: "POST", headers, body: body.toString() });
  const b = record(res.body);
  if (res.status !== 200) {
    throw oauthError(String(b.error ?? ""), String(b.error_description ?? ""), res.status);
  }
  if (typeof b.access_token !== "string" || typeof b.expires_in !== "number") {
    throw new PortalError("invalid_response", "the token endpoint's answer holds no access token", res.status);
  }
  const out: TokenAnswer = { accessToken: b.access_token, expiresAt: now + b.expires_in * 1000 };
  if (typeof b.refresh_token === "string") out.refreshToken = b.refresh_token;
  if (typeof b.id_token === "string") out.idToken = b.id_token;
  return out;
}

// --- ID tokens ----------------------------------------------------------------------------------------------------

function badIdToken(why: string): PortalError {
  return new PortalError("invalid_id_token", `the ID token was refused: ${why}`);
}

function checkClaims(config: PortalClientConfig, idToken: string, nonce?: string): PortalIdClaims {
  let c: Record<string, unknown>;
  try {
    const parts = idToken.split(".");
    if (parts.length !== 3) throw new Error();
    c = jsonPart(parts[1]!);
  } catch {
    throw badIdToken("it is not a JSON web token");
  }
  const aud = Array.isArray(c.aud) ? c.aud : [c.aud];
  const now = (config.now ?? Date.now)() / 1000;
  if (c.iss !== config.issuer) throw badIdToken("another issuer");
  if (!aud.includes(config.clientId)) throw badIdToken("another audience");
  if (c.azp === undefined ? aud.length > 1 : c.azp !== config.clientId) throw badIdToken("another authorised party");
  if (c.typ !== undefined && c.typ !== "ID") throw badIdToken("not an ID token");
  if (typeof c.sub !== "string" || !c.sub) throw badIdToken("no subject");
  if (typeof c.exp !== "number" || c.exp + LEEWAY_S <= now) throw badIdToken("expired");
  if (typeof c.iat !== "number") throw badIdToken("no time of issue");
  if (nonce !== undefined && c.nonce !== nonce) throw badIdToken("the nonce does not match this sign-in");
  return c as unknown as PortalIdClaims;
}

interface Key {
  kid?: string;
  kty?: string;
  use?: string;
  n?: string;
  e?: string;
  crv?: string;
  x?: string;
  y?: string;
}

const keySets = new Map<string, { keys: Key[]; at: number }>();

async function signingKey(config: PortalClientConfig, kid: unknown, kty: string): Promise<Key> {
  const { jwks_uri: uri } = await discover(config);
  const now = (config.now ?? Date.now)();
  const find = (keys: Key[]) => keys.find((k) => k.kid === kid && k.kty === kty && k.use !== "enc");
  const cached = keySets.get(uri);
  if (cached) {
    const key = find(cached.keys);
    if (key && now - cached.at < KEYS_TTL_MS) return key;
    if (!key && now - cached.at < KEYS_RETRY_MS) throw badIdToken("signed with an unknown key");
  }
  const { status, body } = await request(config, uri, {});
  const keys = record(body).keys;
  if (status !== 200 || !Array.isArray(keys)) {
    throw new PortalError("invalid_response", "the issuer's signing keys could not be read", status);
  }
  keySets.set(uri, { keys: keys as Key[], at: now });
  const key = find(keys as Key[]);
  if (!key) throw badIdToken("signed with an unknown key");
  return key;
}

const RSA = "RSASSA-PKCS1-v1_5";
const ALGORITHMS: Record<string, { name: string; hash: string; curve?: string; salt?: number }> = {
  RS256: { name: RSA, hash: "SHA-256" },
  RS384: { name: RSA, hash: "SHA-384" },
  RS512: { name: RSA, hash: "SHA-512" },
  PS256: { name: "RSA-PSS", hash: "SHA-256", salt: 32 },
  ES256: { name: "ECDSA", hash: "SHA-256", curve: "P-256" },
  ES384: { name: "ECDSA", hash: "SHA-384", curve: "P-384" },
};

/**
 * Check an ID token completely: its signature against the issuer's keys, issuer, audience, expiry and, when given,
 * the nonce of the sign-in. For server code that keeps a session of its own.
 */
export async function verifyIdToken(
  config: PortalClientConfig, idToken: string, options: { nonce?: string } = {},
): Promise<PortalIdClaims> {
  const claims = checkClaims(config, idToken, options.nonce);
  const [head, payload, signature] = idToken.split(".") as [string, string, string];
  let header: Record<string, unknown>;
  try {
    header = jsonPart(head);
  } catch {
    throw badIdToken("its header cannot be read");
  }
  const alg = typeof header.alg === "string" && Object.hasOwn(ALGORITHMS, header.alg) ? ALGORITHMS[header.alg] : undefined;
  if (!alg) throw badIdToken("its algorithm is not accepted");
  const kty = alg.curve ? "EC" : "RSA";
  const k = await signingKey(config, header.kid, kty);
  let valid = false;
  try {
    const jwk = alg.curve ? { kty, crv: k.crv!, x: k.x!, y: k.y! } : { kty, n: k.n!, e: k.e! };
    const key = await crypto.subtle.importKey(
      "jwk", jwk, alg.curve ? { name: alg.name, namedCurve: alg.curve } : { name: alg.name, hash: alg.hash }, false,
      ["verify"]);
    const how = alg.curve ? { name: alg.name, hash: alg.hash }
      : alg.salt ? { name: alg.name, saltLength: alg.salt } : { name: alg.name };
    valid = await crypto.subtle.verify(how, key, fromBase64url(signature), new TextEncoder().encode(`${head}.${payload}`));
  } catch {
    valid = false;
  }
  if (!valid) throw badIdToken("the signature does not match");
  return claims;
}

// --- server code --------------------------------------------------------------------------------------------------

/** What the callback of a server-side sign-in is checked against: the request's address and what was kept. */
export interface CodeExchange {
  /** The address the identity provider sent the browser back to, with its query. A path with a query is enough. */
  callbackUrl: string;
  redirectUri: string;
  state: string;
  nonce: string;
  codeVerifier: string;
}

/** Check the callback (`state`, errors) and exchange its code; the ID token is verified, signature and nonce too. */
export async function exchangeCode(config: PortalClientConfig, exchange: CodeExchange): Promise<PortalTokens> {
  const code = callbackCode(config.issuer, exchange.callbackUrl, exchange.state);
  const t = await tokenRequest(config, {
    grant_type: "authorization_code", code, redirect_uri: exchange.redirectUri, code_verifier: exchange.codeVerifier,
  });
  if (!t.idToken) throw new PortalError("invalid_response", "the token endpoint's answer holds no ID token");
  if (!exchange.nonce) throw badIdToken("no nonce was kept for this sign-in");
  const claims = await verifyIdToken(config, t.idToken, { nonce: exchange.nonce });
  return { ...t, idToken: t.idToken, claims };
}

/**
 * New tokens from a refresh token. Matura checks the membership again. A refresh token works once: run one refresh at
 * a time for each session and keep the tokens it answers.
 */
export async function refresh(config: PortalClientConfig, tokens: PortalTokens): Promise<PortalTokens> {
  if (!tokens.refreshToken) throw new PortalError("sign_in_required", "there is no refresh token; sign in again");
  const t = await tokenRequest(config, { grant_type: "refresh_token", refresh_token: tokens.refreshToken });
  if (!t.idToken) return { ...t, idToken: tokens.idToken, claims: tokens.claims };
  const claims = await verifyIdToken(config, t.idToken);
  if (claims.sub !== tokens.claims.sub) throw badIdToken("it is about another person");
  return { ...t, idToken: t.idToken, claims };
}

async function portalRead(config: PortalApiConfig, accessToken: string, suffix: string): Promise<unknown> {
  const base = baseAddress("matura", config.matura, config.allowInsecureHttp);
  if (!/^[A-Za-z0-9-]+$/.test(config.organisation)) {
    throw new TypeError("organisation must be the organisation's address name or id");
  }
  const { status, body } = await request(config, `${base}/v1/portal/${config.organisation}${suffix}`, {
    headers: { Authorization: `Bearer ${accessToken}`, Accept: "application/json" },
  });
  if (status === 200 && body !== undefined) return body;
  const p = record(body);
  // urn:matura:problem:<name>; of the earlier form, https://matura.dev/problems/<name>, the last path segment
  const type = typeof p.type === "string"
    ? p.type.startsWith("urn:matura:problem:") ? p.type.slice("urn:matura:problem:".length) : p.type.slice(p.type.lastIndexOf("/") + 1)
    : "";
  const detail = typeof p.detail === "string" ? p.detail : `HTTP ${status}`;
  throw new PortalError(type || "invalid_response", `Matura refused: ${detail}`, status);
}

/** `GET /v1/portal/{org}`: the organisation, its branding, who is asking and the links to Matura's pages. */
export async function fetchOrganisation(config: PortalApiConfig, accessToken: string): Promise<PortalInfo> {
  const body = await portalRead(config, accessToken, "");
  if (!record(body).organisation) throw new PortalError("invalid_response", "the answer names no organisation");
  return body as PortalInfo;
}

/** `GET /v1/portal/{org}/apps`: the apps the person may open. */
export async function fetchApps(config: PortalApiConfig, accessToken: string): Promise<PortalApp[]> {
  const items = record(await portalRead(config, accessToken, "/apps")).items;
  if (!Array.isArray(items)) throw new PortalError("invalid_response", "the answer holds no list of apps");
  return items as PortalApp[];
}

// --- a portal in the browser --------------------------------------------------------------------------------------

/** The parts of a browser {@link createPortal} uses; tests replace them. */
export interface PortalBrowser {
  location: { href: string; assign(url: string): void };
  history: { state: unknown; replaceState(state: unknown, unused: string, url: string): void };
  /** Holds the `state`, `nonce` and PKCE verifier of a sign-in while the browser is away; never a token. */
  storage: { getItem(key: string): string | null; setItem(key: string, value: string): void; removeItem(key: string): void };
}

export interface PortalOptions extends Common {
  matura: string;
  issuer: string;
  /** A public client: the portal's settings show it when the portal "signs in from the browser". */
  clientId: string;
  organisation: string;
  /** One of the registered return addresses. Default: this page's address without query and fragment. */
  redirectUri?: string;
  /** One of the registered sign-out addresses. Without one, the identity provider shows its own signed-out page. */
  postLogoutRedirectUri?: string;
  browser?: PortalBrowser;
}

export interface Portal {
  /** Leaves for the identity provider. */
  signIn(options?: SignInOptions): Promise<void>;
  /**
   * Call once when the page loads. When the address is the answer to a sign-in, removes it from the address bar and
   * exchanges the code; true when a person is now signed in through it. False for any other address.
   */
  handleCallback(): Promise<boolean>;
  signedIn(): boolean;
  /** The claims of the signed-in person's ID token, or null. */
  user(): PortalIdClaims | null;
  organisation(): Promise<PortalInfo>;
  apps(): Promise<PortalApp[]>;
  /** Forgets the tokens and ends the sign-in at the identity provider. */
  signOut(): Promise<void>;
}

const CALLBACK_PARAMS = ["code", "state", "session_state", "iss", "error", "error_description"];

/**
 * A portal that signs in from the browser. Tokens are kept in memory only, so a reload asks to sign in again, which
 * needs no password while the identity provider's session lasts. The page's Content-Security-Policy needs the
 * origins of `matura` and `issuer` in `connect-src`.
 */
export function createPortal(options: PortalOptions): Portal {
  for (const forbidden of ["clientSecret", "allowInsecureHttp"]) {
    if (forbidden in options) {
      throw new TypeError(`createPortal takes no ${forbidden}: code in a browser holds no secret and uses https`);
    }
  }
  const matura = baseAddress("matura", options.matura);
  secureUrl("issuer", options.issuer);
  const config: PortalClientConfig = { issuer: options.issuer, clientId: options.clientId };
  if (options.fetch) config.fetch = options.fetch;
  if (options.now) config.now = options.now;
  const api: PortalApiConfig = { matura, organisation: options.organisation };
  if (options.fetch) api.fetch = options.fetch;
  const now = options.now ?? Date.now;
  const key = `matura.portal.${options.clientId}`;
  const browser = (): PortalBrowser => {
    if (options.browser) return options.browser;
    const g = globalThis as unknown as Record<string, unknown>;
    if (!g.location || !g.sessionStorage) throw new TypeError("createPortal needs a browser");
    return { location: g.location, history: g.history, storage: g.sessionStorage } as unknown as PortalBrowser;
  };

  let tokens: PortalTokens | null = null;
  let refreshing: Promise<PortalTokens> | null = null;
  let session = 0; // a refresh that finishes after a sign-out must not sign in again

  const forget = () => {
    tokens = null;
    refreshing = null;
    session++;
  };

  const renew = (): Promise<PortalTokens> => {
    if (refreshing) return refreshing;
    const current = tokens;
    const mine = session;
    if (!current?.refreshToken) {
      forget();
      return Promise.reject(new PortalError("sign_in_required", "sign in again"));
    }
    const run = (async () => {
      try {
        const t = await tokenRequest(config, { grant_type: "refresh_token", refresh_token: current.refreshToken! });
        const claims = t.idToken ? checkClaims(config, t.idToken) : current.claims;
        if (claims.sub !== current.claims.sub) throw badIdToken("it is about another person");
        if (mine !== session) throw new PortalError("sign_in_required", "signed out meanwhile");
        tokens = { ...t, idToken: t.idToken ?? current.idToken, claims };
        return tokens;
      } catch (err) {
        // anything but a lost connection or a passing failure of the identity provider ends the session here
        const passing = err instanceof PortalError && (err.code === "network" || err.status >= 500);
        if (!passing && mine === session) forget();
        if (err instanceof PortalError && err.code === "invalid_grant") {
          throw new PortalError("sign_in_required", "the sign-in has ended; sign in again", err.status);
        }
        throw err;
      } finally {
        if (mine === session) refreshing = null;
      }
    })();
    refreshing = run;
    return run;
  };

  const read = async <T>(call: (accessToken: string) => Promise<T>): Promise<T> => {
    if (!tokens) throw new PortalError("sign_in_required", "sign in first");
    let t = now() < tokens.expiresAt - SKEW_MS ? tokens : await renew();
    try {
      return await call(t.accessToken);
    } catch (err) {
      if (!(err instanceof PortalError) || err.status !== 401) throw err;
      // once more with a new token, unless another request already got one
      t = tokens && tokens.accessToken !== t.accessToken ? tokens : await renew();
      return call(t.accessToken);
    }
  };

  return {
    async signIn(signInOptions: SignInOptions = {}) {
      const b = browser();
      const here = new URL(b.location.href);
      const redirectUri = options.redirectUri ?? here.origin + here.pathname;
      const { url, ...flow } = await authorizationUrl(config, { ...signInOptions, redirectUri });
      b.storage.setItem(key, JSON.stringify({ ...flow, redirectUri }));
      b.location.assign(url);
    },

    async handleCallback() {
      const b = browser();
      const callbackUrl = b.location.href;
      const here = new URL(callbackUrl);
      if (!here.searchParams.has("state") || !(here.searchParams.has("code") || here.searchParams.has("error"))) {
        return false;
      }
      for (const name of CALLBACK_PARAMS) here.searchParams.delete(name);
      b.history.replaceState(b.history.state, "", here.href); // the code leaves the address bar before anything else
      const stored = b.storage.getItem(key);
      b.storage.removeItem(key);
      let flow: Record<string, unknown> = {};
      try {
        flow = record(JSON.parse(stored ?? "{}"));
      } catch {
        // treated as no sign-in under way
      }
      const text = (name: string) => (typeof flow[name] === "string" ? (flow[name] as string) : "");
      const code = callbackCode(options.issuer, callbackUrl, text("state"));
      const mine = session;
      const t = await tokenRequest(config, {
        grant_type: "authorization_code", code, redirect_uri: text("redirectUri"), code_verifier: text("codeVerifier"),
      });
      if (!t.idToken || !text("nonce")) throw badIdToken("none came, or no nonce was kept");
      // received straight from the token endpoint over TLS: its claims are checked (OpenID Connect Core 3.1.3.7)
      const claims = checkClaims(config, t.idToken, text("nonce"));
      if (mine !== session) return false;
      tokens = { ...t, idToken: t.idToken, claims };
      return true;
    },

    signedIn: () => tokens !== null,
    user: () => tokens?.claims ?? null,
    organisation: () => read((token) => fetchOrganisation(api, token)),
    apps: () => read((token) => fetchApps(api, token)),

    async signOut() {
      const b = browser();
      const idToken = tokens?.idToken;
      forget();
      b.storage.removeItem(key);
      const d = await discover(config);
      if (!d.end_session_endpoint) return;
      const url = new URL(d.end_session_endpoint);
      url.searchParams.set("client_id", options.clientId);
      if (idToken) url.searchParams.set("id_token_hint", idToken);
      if (options.postLogoutRedirectUri) url.searchParams.set("post_logout_redirect_uri", options.postLogoutRedirectUri);
      b.location.assign(url.href);
    },
  };
}
