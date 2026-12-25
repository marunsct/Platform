// SPDX-License-Identifier: Apache-2.0
/**
 * API keys: verifying what a script sends in place of an access token (contract §8, docs/guide/api-keys.md). It uses
 * fetch and WebCrypto only, as the sign-in kit does.
 */

import { hex, sha256, utf8 } from "./bytes.js";
import type { MaturaAPI, MaturaAPIOptions } from "./feed.js";
import { Principal, type Claims } from "./principal.js";

/** Starts every API key. */
export const API_KEY_PREFIX = "mk_";
const KEY = /^mk_[A-Za-z0-9_-]{43}$/;

/**
 * maturad did not answer, so the key can be neither accepted nor refused: answer 503 with `Retry-After`
 * (`retryAfterSeconds`).
 */
export class APIKeysUnavailable extends Error {
  readonly status = 503;
  readonly retryAfterSeconds = 5;
  constructor(message: string, options?: ErrorOptions) {
    super(message, options);
    this.name = "APIKeysUnavailable";
  }
}

/** Whether a bearer value is meant as an API key, not as an access token. */
export function isApiKey(value: string): boolean {
  return value.startsWith(API_KEY_PREFIX);
}

export interface ApiKeysOptions {
  /** The longest a working key's answer is kept (default 60 s; maturad may say less). */
  ttlMs?: number;
  /** How long a refusal is kept (default 10 s). */
  negativeTtlMs?: number;
  /** Working keys held, and as many refused ones (default 10,000). */
  maxEntries?: number;
  /** Milliseconds, for tests. */
  now?: () => number;
}

/** Verifies API keys; see {@link apiKeys}. */
export interface ApiKeys {
  /** The principal the key acts as, with `apiKey` set; null for a key that does not work at this app. */
  verify(key: string): Promise<Principal | null>;
}

interface Endpoint {
  baseUrl: string;
  auth: string;
  timeoutMs: number;
  fetch: typeof fetch | undefined;
}

function endpointOf(client: MaturaAPI | MaturaAPIOptions): Endpoint {
  if ("clientSecret" in client) {
    const auth = "Basic " + btoa(String.fromCharCode(...utf8(`${client.clientId}:${client.clientSecret}`)));
    return { baseUrl: client.baseUrl.replace(/\/+$/, ""), auth, timeoutMs: client.timeoutMs ?? 10_000, fetch: client.fetch };
  }
  return { baseUrl: client.baseUrl, auth: client["auth"], timeoutMs: client["timeoutMs"], fetch: client["fetchImpl"] };
}

/** One request, not repeated: the caller of the app is waiting. */
async function ask(to: Endpoint, app: string, key: string): Promise<unknown> {
  const response = await (to.fetch ?? globalThis.fetch)(`${to.baseUrl}/v1/apps/${encodeURIComponent(app)}/api-keys:verify`, {
    method: "POST", redirect: "error", signal: AbortSignal.timeout(to.timeoutMs), body: JSON.stringify({ key }),
    headers: { authorization: to.auth, accept: "application/json", "content-type": "application/json" },
  });
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  return response.json();
}

function read(answer: unknown): { principal: Principal | null; ttlMs: number } {
  const { active, ttl, principal: claims } = answer as { active?: unknown; ttl?: unknown; principal?: Claims };
  if (active === false) return { principal: null, ttlMs: 0 };
  const key = claims?.["api_key"] as { id?: unknown; name?: unknown; expires_at?: unknown } | undefined;
  const expiresAt = new Date(String(key?.expires_at));
  if (active !== true || typeof ttl !== "number" || !claims?.["sub"] || !claims["tid"] || !key?.id || Number.isNaN(+expiresAt)) {
    throw new Error("the answer makes no sense");
  }
  // whatever the answer says: a key is nobody's second factor, and no agent acts through one
  const principal = new Principal({
    ...Principal.fromClaims(claims), mfa: false, actor: null,
    apiKey: Object.freeze({ id: String(key.id), name: String(key.name), expiresAt }),
  });
  return { principal, ttlMs: ttl * 1000 };
}

/**
 * Asks maturad whom an API key acts as, and keeps the answer: a working key's for 60 seconds at most, a refused one's
 * for 10. So a key that was revoked, or whose holder lost a permission, stops within 60 seconds. When maturad does not
 * answer, nothing older is used: {@link APIKeysUnavailable}. Keys are held by their SHA-256. Make one per process.
 *
 * ```ts
 * const keys = apiKeys({ baseUrl: MATURA_URL, clientId: "notes", clientSecret: MATURA_APP_SECRET }, "notes");
 * const principal = await keys.verify(key); // null: not a key that works here
 * ```
 */
export function apiKeys(client: MaturaAPI | MaturaAPIOptions, app: string, options: ApiKeysOptions = {}): ApiKeys {
  const to = endpointOf(client);
  const { ttlMs = 60_000, negativeTtlMs = 10_000, maxEntries = 10_000, now = Date.now } = options;
  interface Entry { until: number; principal: Principal | null }
  // apart, so that wrong keys push out no working one
  const good = new Map<string, Entry>();
  const bad = new Map<string, Entry>();
  const keep = (held: Map<string, Entry>, digest: string, entry: Entry): void => {
    held.delete(digest);
    for (const oldest of held.keys()) {
      if (held.size < maxEntries) break;
      held.delete(oldest);
    }
    held.set(digest, entry);
  };
  return {
    async verify(key) {
      if (!KEY.test(key)) return null;
      const digest = hex(await sha256(key));
      const asked = now(); // an answer counts from before it was given
      for (const held of [good, bad]) {
        const entry = held.get(digest);
        if (entry && asked < entry.until) return entry.principal;
        held.delete(digest);
      }
      let got: ReturnType<typeof read>;
      try {
        got = read(await ask(to, app, key));
      } catch (err) {
        throw new APIKeysUnavailable(`maturad did not verify an API key: ${(err as Error)?.message}`, { cause: err });
      }
      if (got.principal) keep(good, digest, { until: asked + Math.min(got.ttlMs, ttlMs), principal: got.principal });
      else keep(bad, digest, { until: asked + negativeTtlMs, principal: null });
      return got.principal;
    },
  };
}
