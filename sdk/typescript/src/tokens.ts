// SPDX-License-Identifier: Apache-2.0
/** Access-token verification against the Matura realm's signing keys (contract §2, level 1). */

// WebCrypto and no node: module at run time, so that a token is also checked where Next.js runs its middleware.
import type { webcrypto } from "node:crypto";

import { text, unb64url, utf8, type Bytes } from "./bytes.js";
import { Principal, type Claims } from "./principal.js";
import type { Revocations } from "./revocations.js";

/** Signature algorithms Matura tokens may use. `none` and HMAC (`HS*`) are always refused. */
export const ALGORITHMS = ["RS256", "RS384", "RS512", "PS256", "ES256", "ES384"] as const;
export type Algorithm = (typeof ALGORITHMS)[number];

/** The token is missing, malformed, expired, for another audience, signed by an unknown key or not an access token. */
export class InvalidToken extends Error {
  readonly status = 401;
  constructor(message: string) {
    super(message);
    this.name = "InvalidToken";
  }
}

/**
 * No signing key has been loaded because the JWKS endpoint failed, so no token can be judged: answer 503 with
 * `Retry-After` and let the caller retry; it is not signed out. It is not an {@link InvalidToken}.
 */
export class KeysUnavailable extends Error {
  readonly status = 503;
  /** When the endpoint is asked again at the latest, in seconds. */
  readonly retryAfterSeconds: number;
  constructor(message: string, retryAfterSeconds = 10) {
    super(message);
    this.name = "KeysUnavailable";
    this.retryAfterSeconds = retryAfterSeconds;
  }
}

/**
 * The token is valid, but the permissions its `perms_ref` stands for could not be read (`rolePermissions` failed): answer
 * 503 with `Retry-After`. It is not an {@link InvalidToken}.
 */
export class PermissionsUnavailable extends Error {
  readonly status = 503;
  readonly retryAfterSeconds = 5;
  constructor(message: string, options?: { cause?: unknown }) {
    super(message, options);
    this.name = "PermissionsUnavailable";
  }
}

/** Returns the permissions of an app's roles, all of them together, in any order. */
export type RolePermissions = (roles: readonly string[]) => readonly string[] | Promise<readonly string[]>;

export interface Jwk extends webcrypto.JsonWebKey {
  kid?: string;
  alg?: string;
  use?: string;
}

export interface JwkSet {
  keys: Jwk[];
}

export interface VerifierOptions {
  /** `https://<matura-host>/realms/matura`; a trailing slash is ignored. */
  issuer: string;
  /** The app's client id. */
  audience: string;
  /** Defaults to `${issuer}/protocol/openid-connect/certs`. */
  jwksUrl?: string;
  /** A static JWK Set (no network), for tests with {@link FakeIssuer} or pinned keys. */
  jwks?: JwkSet;
  /** Clock skew allowed on `exp`, `nbf` and `iat`, in seconds (default 30). */
  leewaySeconds?: number;
  /** How long fetched keys are reused, in seconds (default 300). */
  jwksCacheSeconds?: number;
  /** Minimum time between fetch attempts after an unknown `kid` or a failed fetch, in seconds (default 10). */
  jwksRefetchMinSeconds?: number;
  /** How long one JWKS fetch may take, in seconds (default 10). */
  jwksTimeoutSeconds?: number;
  /**
   * How long a token with an unknown `kid` waits for the fetch before it is refused, when other keys are already held,
   * in seconds (default 2). With no keys yet, callers wait for the fetch itself.
   */
  jwksUnknownKidWaitSeconds?: number;
  /** Current time in Unix seconds, for tests. */
  now?: () => number;
  /** `fetch` implementation (default: the global one). */
  fetch?: typeof fetch;
  /**
   * Revocations checked after the signature and claims: a revoked token fails like an invalid one, and so does a token
   * without `iat`, which no revocation could be compared with.
   */
  revocations?: Revocations;
  /**
   * The permissions of a token that carries `perms_ref` instead of `perms` (over 40), so that `verify` returns a principal
   * with them ({@link rolePermissions} reads them from `matura_app_role`). Without it such a principal has no
   * permissions, and {@link requirePermission} throws {@link PermissionsNotExpanded} (500).
   */
  rolePermissions?: RolePermissions;
}

const HASH: Record<Algorithm, string> = {
  RS256: "SHA-256", RS384: "SHA-384", RS512: "SHA-512", PS256: "SHA-256", ES256: "SHA-256", ES384: "SHA-384",
};
const CURVE: Partial<Record<Algorithm, string>> = { ES256: "P-256", ES384: "P-384" };

/** The public part of `jwk` for one algorithm: a JWK may say things (`use`, `key_ops`) that WebCrypto trips over. */
function importKey(jwk: Jwk, alg: Algorithm): Promise<webcrypto.CryptoKey> {
  const [key, params] = alg.startsWith("ES")
    ? [{ kty: "EC", crv: jwk.crv, x: jwk.x, y: jwk.y }, { name: "ECDSA", namedCurve: CURVE[alg]! }]
    : [{ kty: "RSA", n: jwk.n, e: jwk.e },
      { name: alg.startsWith("PS") ? "RSA-PSS" : "RSASSA-PKCS1-v1_5", hash: HASH[alg] }];
  return crypto.subtle.importKey("jwk", key as webcrypto.JsonWebKey, params, false, ["verify"]);
}

function b64urlJson(part: string): Record<string, unknown> {
  let v: unknown;
  try {
    v = JSON.parse(text(unb64url(part)!));
  } catch {
    throw new InvalidToken("malformed token");
  }
  if (!v || typeof v !== "object" || Array.isArray(v)) throw new InvalidToken("malformed token");
  return v as Record<string, unknown>;
}

function isAlgorithm(a: unknown): a is Algorithm {
  return typeof a === "string" && (ALGORITHMS as readonly string[]).includes(a);
}

function keyFits(jwk: Jwk, alg: Algorithm): boolean {
  if (jwk.use && jwk.use !== "sig") return false;
  if (jwk.alg && jwk.alg !== alg) return false;
  if (alg.startsWith("ES")) return jwk.kty === "EC" && jwk.crv === CURVE[alg];
  return jwk.kty === "RSA";
}

function isNumber(v: unknown): v is number {
  return typeof v === "number" && Number.isFinite(v);
}

const LOGOUT_EVENT = "http://schemas.openid.net/event/backchannel-logout";

const ACCESS_HEADER_TYPES: readonly string[] = ["jwt", "at+jwt", "application/at+jwt"];

/**
 * Refuse the other tokens an issuer signs with the same keys (contract §2.1): an ID token names the app as its audience
 * too. Keycloak sets the `typ` claim (`Bearer`, `ID`, `Refresh`, `Logout`); without it, a claim only ID or logout
 * tokens carry gives them away.
 */
function checkAccessToken(header: Record<string, unknown>, claims: Record<string, unknown>): void {
  const h = header["typ"];
  if (h !== undefined && !(typeof h === "string" && ACCESS_HEADER_TYPES.includes(h.toLowerCase()))) {
    throw new InvalidToken(`invalid token: not an access token (header typ ${String(h)})`);
  }
  const typ = claims["typ"];
  if (typ !== undefined) {
    if (typ !== "Bearer") throw new InvalidToken(`invalid token: not an access token (typ ${String(typ)})`);
    return;
  }
  const marker = ["nonce", "at_hash", "c_hash", "events"].find((name) => name in claims);
  if (marker) throw new InvalidToken(`invalid token: not an access token (it has the "${marker}" claim)`);
}

/**
 * Verifies Matura access tokens: signature (JWKS, cached), issuer, audience (the app's client id), expiry, and that
 * it is an access token: ID, refresh and logout tokens are refused (contract §2.1).
 *
 * Keys come from the realm's JWKS endpoint, cached for `jwksCacheSeconds`; a token with an unknown `kid` triggers one
 * refetch (at most every `jwksRefetchMinSeconds`), so key rotation works without a restart. A token signed with a key
 * already held never waits for a fetch: an expired cache is refreshed beside it. While the endpoint is down or hangs,
 * the known keys keep working and it is asked at most once every `jwksRefetchMinSeconds`.
 */
export class Verifier {
  readonly issuer: string;
  readonly audience: string;
  readonly jwksUrl: string;
  readonly leewaySeconds: number;
  private readonly cacheSeconds: number;
  private readonly refetchMinSeconds: number;
  private readonly timeoutMs: number;
  private readonly unknownWaitMs: number;
  private readonly clock: () => number;
  private readonly fetchImpl: typeof fetch | undefined;
  private readonly isStatic: boolean;
  private readonly revocations: Revocations | undefined;
  private readonly rolePermissions: RolePermissions | undefined;
  private keys: Jwk[] = [];
  private fetchedAt = -Infinity; // last successful fetch
  private triedAt = -Infinity; // last finished attempt
  private inflight: Promise<void> | null = null;
  private lastError = "";
  private readonly imported = new WeakMap<Jwk, Map<Algorithm, webcrypto.CryptoKey>>();

  constructor(opts: VerifierOptions) {
    this.issuer = opts.issuer.replace(/\/+$/, "");
    this.audience = opts.audience;
    this.jwksUrl = opts.jwksUrl ?? `${this.issuer}/protocol/openid-connect/certs`;
    this.leewaySeconds = opts.leewaySeconds ?? 30;
    this.cacheSeconds = opts.jwksCacheSeconds ?? 300;
    this.refetchMinSeconds = opts.jwksRefetchMinSeconds ?? 10;
    this.timeoutMs = Math.ceil((opts.jwksTimeoutSeconds ?? 10) * 1000);
    this.unknownWaitMs = Math.ceil((opts.jwksUnknownKidWaitSeconds ?? 2) * 1000);
    this.clock = opts.now ?? (() => Date.now() / 1000);
    this.fetchImpl = opts.fetch;
    this.isStatic = opts.jwks !== undefined;
    this.revocations = opts.revocations;
    this.rolePermissions = opts.rolePermissions;
    if (opts.jwks) this.keys = [...(opts.jwks.keys ?? [])];
  }

  /**
   * Verify a token and return its {@link Principal}; throws {@link InvalidToken}, {@link KeysUnavailable} when no
   * signing key could be loaded, or {@link PermissionsUnavailable} when `rolePermissions` failed.
   */
  async verify(token: string): Promise<Principal> {
    const { header, claims } = await this.signed(token);
    this.checkClaims(claims);
    checkAccessToken(header, claims);
    if (this.revocations) {
      if (claims["iat"] === undefined) throw new InvalidToken('invalid token: Token is missing the "iat" claim');
      if (this.revocations.revoked(claims)) throw new InvalidToken("token revoked");
    }
    const principal = Principal.fromClaims(claims as Claims);
    if (!principal.permsRef || !this.rolePermissions) return principal;
    try {
      return principal.withPermissions(await this.rolePermissions(principal.roles));
    } catch (err) {
      throw new PermissionsUnavailable("cannot read the permissions of the caller's roles", { cause: err });
    }
  }

  /**
   * Verify a back-channel logout token (contract §2) and return its `sid`, the Keycloak session that ended. A token
   * without `sid` is refused. Throws as {@link verify} does.
   */
  async verifyLogoutToken(token: string): Promise<string> {
    const { header, claims } = await this.signed(token);
    const refuse = (why: string): never => {
      throw new InvalidToken(`invalid logout token: ${why}`);
    };
    const h = header["typ"];
    if (h !== undefined && !(typeof h === "string" && ["logout+jwt", "jwt"].includes(h.toLowerCase()))) refuse("header typ");
    if (claims["typ"] !== undefined && claims["typ"] !== "Logout") refuse("typ");
    const events = claims["events"];
    const event = events && typeof events === "object" ? (events as Record<string, unknown>)[LOGOUT_EVENT] : undefined;
    if (!event || typeof event !== "object" || Array.isArray(event)) refuse("it does not say that a session ended");
    if ("nonce" in claims) refuse("it has a nonce");
    const { iat, exp, sid } = claims;
    if (!isNumber(iat)) return refuse("no iat");
    this.checkTimes(claims);
    if (exp === undefined && iat < this.clock() - 300 - this.leewaySeconds) refuse("too old");
    this.checkParties(claims);
    if (typeof sid !== "string" || !sid) return refuse("no sid");
    return sid;
  }

  /** The header and claims of a token whose signature is good. */
  private async signed(token: string): Promise<{ header: Record<string, unknown>; claims: Record<string, unknown> }> {
    if (typeof token !== "string") throw new InvalidToken("malformed token");
    const parts = token.split(".");
    if (parts.length !== 3) throw new InvalidToken("malformed token");
    const [h, p, s] = parts as [string, string, string];
    const header = b64urlJson(h);
    const alg = header["alg"];
    if (!isAlgorithm(alg)) throw new InvalidToken(`invalid token: the algorithm ${String(alg)} is not allowed`);
    const kid = typeof header["kid"] === "string" ? header["kid"] : undefined;
    const claims = b64urlJson(p);
    const sig = unb64url(s);
    if (!sig?.length) throw new InvalidToken("malformed token");
    const key = await this.key(kid, alg);
    if (!(await this.signatureOk(alg, key, utf8(`${h}.${p}`), sig))) {
      throw new InvalidToken("invalid token: signature verification failed");
    }
    return { header, claims };
  }

  private async signatureOk(alg: Algorithm, key: webcrypto.CryptoKey, data: Bytes, sig: Bytes): Promise<boolean> {
    // the salt is as long as the hash; the other algorithms do not look at it
    const params = { name: key.algorithm.name, hash: HASH[alg], saltLength: 32 };
    try {
      return await crypto.subtle.verify(params, key, sig, data);
    } catch {
      return false;
    }
  }

  private checkClaims(c: Record<string, unknown>): void {
    for (const name of ["exp", "iss", "sub", "aud"]) {
      if (c[name] === undefined || c[name] === null) {
        throw new InvalidToken(`invalid token: Token is missing the "${name}" claim`);
      }
    }
    this.checkTimes(c);
    this.checkParties(c);
    if (typeof c["sub"] !== "string" || c["sub"] === "") throw new InvalidToken("invalid token: sub must be a string");
  }

  private checkTimes(c: Record<string, unknown>): void {
    const now = this.clock();
    const exp = c["exp"];
    if (exp !== undefined && !isNumber(exp)) throw new InvalidToken("invalid token: exp must be a number");
    if (exp !== undefined && exp <= now - this.leewaySeconds) throw new InvalidToken("token expired");
    const nbf = c["nbf"];
    if (nbf !== undefined) {
      if (!isNumber(nbf)) throw new InvalidToken("invalid token: nbf must be a number");
      if (nbf > now + this.leewaySeconds) throw new InvalidToken("invalid token: the token is not yet valid (nbf)");
    }
    const iat = c["iat"];
    if (iat !== undefined && !isNumber(iat)) throw new InvalidToken("invalid token: iat must be a number");
    if (iat !== undefined && iat > now + this.leewaySeconds) {
      throw new InvalidToken("invalid token: the token is issued in the future (iat)");
    }
  }

  private checkParties(c: Record<string, unknown>): void {
    if (c["iss"] !== this.issuer) throw new InvalidToken("invalid token: invalid issuer");
    const aud = c["aud"];
    const auds = Array.isArray(aud) ? aud : [aud];
    if (!auds.every((a) => typeof a === "string") || !auds.includes(this.audience)) {
      throw new InvalidToken("invalid token: audience doesn't match");
    }
  }

  private find(kid: string | undefined, alg: Algorithm): Jwk | undefined {
    return this.keys.find((k) => (kid === undefined || k.kid === kid) && keyFits(k, alg));
  }

  private async key(kid: string | undefined, alg: Algorithm): Promise<webcrypto.CryptoKey> {
    let jwk: Jwk | undefined;
    if (this.isStatic) {
      jwk = this.find(kid, alg);
    } else {
      jwk = this.find(kid, alg);
      if (jwk) {
        // nobody holding a known key waits for the refresh; a failed one leaves the keys as they are
        if (this.clock() - this.fetchedAt > this.cacheSeconds && this.mayFetch()) void this.refresh().catch(() => {});
      } else if (this.inflight || this.mayFetch()) {
        // an unknown kid usually means the realm rotated its keys: refetch once, but not more than every few seconds
        await this.awaitRefresh();
        jwk = this.find(kid, alg);
      }
      if (!jwk && this.keys.length === 0) {
        const why = `cannot find the token's signing key: ${this.lastError || "the JWKS has no keys"}`;
        if (this.lastError) throw new KeysUnavailable(why, Math.ceil(this.refetchMinSeconds));
        throw new InvalidToken(why);
      }
    }
    if (!jwk) throw new InvalidToken("token signed with an unknown key");
    const held = this.imported.get(jwk) ?? new Map<Algorithm, webcrypto.CryptoKey>();
    this.imported.set(jwk, held);
    let key = held.get(alg);
    if (!key) {
      try {
        key = await importKey(jwk, alg);
      } catch {
        throw new InvalidToken("token signed with an unusable key");
      }
      held.set(alg, key);
    }
    return key;
  }

  /** Whether the last attempt, successful or not, is long enough ago to ask the endpoint again. */
  private mayFetch(): boolean {
    return this.clock() - this.triedAt >= this.refetchMinSeconds;
  }

  /**
   * Wait for a refetch of the keys, however it ends. With keys held, only for `jwksUnknownKidWaitSeconds`: the fetch
   * goes on, and the token is judged by the keys there are.
   */
  private async awaitRefresh(): Promise<void> {
    const done = this.refresh().catch(() => {});
    if (this.keys.length === 0) return done; // nothing to serve meanwhile
    let timer: NodeJS.Timeout | undefined;
    const bound = new Promise<void>((resolve) => {
      timer = setTimeout(resolve, this.unknownWaitMs);
    });
    try {
      await Promise.race([done, bound]);
    } finally {
      clearTimeout(timer);
    }
  }

  private refresh(): Promise<void> {
    if (!this.inflight) {
      this.inflight = this.fetchJwks().finally(() => {
        this.triedAt = this.clock();
        this.inflight = null;
      });
    }
    return this.inflight;
  }

  private async fetchJwks(): Promise<void> {
    const f = this.fetchImpl ?? globalThis.fetch;
    const abort = new AbortController();
    let timer: NodeJS.Timeout | undefined;
    // the race ends the attempt also when a `fetch` of the caller's ignores the signal
    const late = new Promise<never>((_resolve, reject) => {
      timer = setTimeout(() => {
        const err = new Error(`no answer from ${this.jwksUrl} within ${this.timeoutMs} ms`);
        reject(err);
        abort.abort(err);
      }, this.timeoutMs);
    });
    const read = async (): Promise<unknown> => {
      const r = await f(this.jwksUrl, { headers: { accept: "application/json" }, signal: abort.signal });
      if (!r.ok) throw new Error(`HTTP ${r.status} from ${this.jwksUrl}`);
      return ((await r.json()) as { keys?: unknown } | null)?.keys;
    };
    let keys: unknown;
    try {
      keys = await Promise.race([read(), late]);
      if (!Array.isArray(keys)) throw new Error("the JWKS has no keys");
    } catch (err) {
      this.lastError = (err as Error).message || "the fetch failed"; // the old keys (if any) stay
      throw err;
    } finally {
      clearTimeout(timer);
    }
    this.keys = (keys as unknown[]).filter((k): k is Jwk => !!k && typeof k === "object");
    this.fetchedAt = this.clock();
    this.lastError = "";
  }
}

/** The token of an `Authorization: Bearer …` header. */
export function bearer(authorization: string | null | undefined): string {
  if (!authorization) throw new InvalidToken("sign in: send Authorization: Bearer <token>");
  const i = authorization.indexOf(" ");
  const scheme = i < 0 ? authorization : authorization.slice(0, i);
  const token = i < 0 ? "" : authorization.slice(i + 1).trim();
  if (scheme.toLowerCase() !== "bearer" || !token) throw new InvalidToken("expected Authorization: Bearer <token>");
  return token;
}
