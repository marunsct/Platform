// SPDX-License-Identifier: Apache-2.0
/** The rules of the sign-in kit that need no state: the same in every language, held by docs/contract/signin-vectors.json. */

import { b64url, sameText, sha256 } from "../bytes.js";
import { PART } from "./cookies.js";
import { sealedLength } from "./seal.js";

/** Status and text of the error page, by code. */
export const ERRORS = {
  state: [400, "This sign-in was started somewhere else or took too long. Start again."],
  not_a_member: [403, "You are not a member of this organisation."],
  app_not_enabled: [403, "This organisation does not use this app."],
  tenant_suspended: [403, "This organisation is suspended."],
  tenant_pending_deletion: [403, "This organisation is being deleted."],
  no_organisation: [403, "You do not belong to an organisation yet."],
  access_denied: [403, "Sign-in was refused."],
  step_up_failed: [403, "This needs your second factor, and the sign-in did not include it."],
  forbidden: [403, "You do not have the permission this needs. Ask an administrator of your organisation."],
  sign_in_failed: [500, "Sign-in did not work. Try again."],
  session_too_large: [500, "This sign-in is too large for a cookie. Give the sign-in kit a session store."],
  unavailable: [503, "Sign-in is not available right now. Try again in a moment."],
} as const satisfies Record<string, readonly [number, string]>;

/** Refusals that have a page. */
export type ErrorCode = keyof typeof ERRORS;

/** Refusals that are always JSON (or a redirect to sign-in), with their status. */
export const OTHER_ERRORS = {
  signed_out: 401,
  step_up_required: 401,
  invalid_token: 401,
  cross_site: 403,
  key_not_allowed: 403,
  too_many_permissions: 400,
  permissions_not_expanded: 500,
  method_not_allowed: 405,
  not_found: 404,
} as const;

/** Every code of the `Matura-Error` header and of `{"error": …}`. */
export type RefusalCode = ErrorCode | keyof typeof OTHER_ERRORS;

/** A path of this app: printable ASCII, one `/` first, then neither `/` nor `\`. */
export function returnToOk(value: string | null | undefined): value is string {
  return typeof value === "string" && value.length <= 2000 && /^\/(?:[!-.0-[\]-~][!-~]*)?$/.test(value);
}

export function organisationOk(value: string): boolean {
  return /^(?:[a-z0-9-]{1,63}|@choose|@last)$/.test(value);
}

/** Whether a request that changes something comes from the app's own pages. */
export function sameSite(headers: Headers, origin: string): boolean {
  const from = headers.get("origin");
  if (from !== null && from !== "null") return from === origin;
  return headers.get("sec-fetch-site") === "same-origin";
}

/** Whether the request is a navigation, which `require` may redirect. */
export function isNavigation(method: string, headers: Headers): boolean {
  return method === "GET" && isPage(method, headers, false);
}

/** Whether a refusal is a page, else JSON. A post is answered with one only by /switch and /sign-out (`posts`). */
export function isPage(method: string, headers: Headers, posts: boolean): boolean {
  if (method !== "GET" && !(posts && method === "POST")) return false;
  const mode = headers.get("sec-fetch-mode");
  return (headers.get("accept") ?? "").toLowerCase().includes("text/html") && (mode === null || mode === "navigate");
}

function moved(address: string, from: string, to: string): string {
  return address.startsWith(`${from}/`) ? to + address.slice(from.length) : address;
}

/** An address of discovery as the backend reaches it. `internal` is "" without internalIssuer. */
export function backendAddress(found: string, issuer: string, internal: string): string {
  return internal ? moved(found, issuer, internal) : found;
}

/** An address of discovery as the browser reaches it. */
export function browserAddress(found: string, issuer: string, internal: string): string {
  return internal ? moved(found, internal, issuer) : found;
}

/** A sign-in that was started and not finished: state, PKCE verifier, return_to, organisation, step-up, attempt, time. */
export interface Pending {
  s: string;
  c: string;
  r: string;
  o: string;
  u: boolean;
  n: number;
  t: number;
}

export async function authorizationParameters(clientId: string, redirectUri: string, p: Pending): Promise<URLSearchParams> {
  const q = new URLSearchParams({
    response_type: "code", client_id: clientId, redirect_uri: redirectUri, scope: "openid", state: p.s,
    code_challenge: b64url(await sha256(p.c)), code_challenge_method: "S256",
  });
  if (p.o) q.set("matura_tenant", p.o);
  if (p.u) q.set("acr_values", "2");
  return q;
}

const PENDING_SECONDS = 600;
const PENDING_MAX = 3;

export function pendingText(p: readonly Pending[]): string {
  return JSON.stringify({ v: 1, p });
}

const fresh = (list: readonly Pending[], now: number): Pending[] => list.filter((p) => now - p.t <= PENDING_SECONDS);

/** The pending sign-ins with one more, the newest last. */
export function addPending(list: readonly Pending[], p: Pending, now: number): Pending[] {
  let out = [...fresh(list, now), p].slice(-PENDING_MAX);
  while (out.length > 1 && sealedLength(pendingText(out)) > PART) out = out.slice(1);
  return out;
}

/** The pending sign-in of `state`, and the others. */
export function takePending(list: readonly Pending[], state: string, now: number): { found?: Pending; rest: Pending[] } {
  const rest = fresh(list, now);
  const i = rest.findIndex((p) => state !== "" && sameText(p.s, state));
  if (i < 0) return { rest };
  const [found] = rest.splice(i, 1);
  return { found: found!, rest };
}

export type Again = "again" | "again_with_step_up";

const TENANT_REFUSALS: readonly string[] = ["not_a_member", "app_not_enabled", "tenant_suspended", "tenant_pending_deletion"];

/** The outcome of `error=…` at the callback; `second` when this sign-in was already the one more. */
export function callbackError(error: string, description: string | null | undefined, second: boolean): ErrorCode | Again {
  if (error === "access_denied") {
    if (description && TENANT_REFUSALS.includes(description)) return description as ErrorCode;
    if (description === "mfa_required") return second ? "step_up_failed" : "again_with_step_up";
    if (description === "session_expired" && !second) return "again";
    return "access_denied";
  }
  return error === "temporarily_unavailable" || error === "server_error" ? "unavailable" : "sign_in_failed";
}

export type RefreshOutcome = ErrorCode | "spent" | "session_expired" | "step_up_required";

/** The error code in a token endpoint's answer. */
export function oauthError(body: string | null): { error: string; description: string } {
  const read = (): { error?: unknown; error_description?: unknown } | null => {
    try {
      return JSON.parse(body ?? "");
    } catch {
      return null; // a proxy's page
    }
  };
  const v = read();
  const str = (x: unknown) => (typeof x === "string" ? x : "");
  return { error: str(v?.error), description: str(v?.error_description) };
}

/** What a refused token request means (`status` null: no answer), at a code exchange or at a refresh. */
export function tokenError(status: number | null, body: string | null, at: "first" | "second"): ErrorCode | Again;
export function tokenError(status: number | null, body: string | null, at: "refresh"): RefreshOutcome;
export function tokenError(status: number | null, body: string | null, at: "first" | "second" | "refresh"): RefreshOutcome | Again {
  const { error, description } = oauthError(body);
  if (status === null || status === 429 || status >= 500 || error === "temporarily_unavailable") return "unavailable";
  if (error === "access_denied") {
    if (at !== "refresh") return callbackError(error, description, at === "second");
    if (description === "mfa_required") return "step_up_required";
    if (description === "session_expired") return "session_expired";
    return callbackError(error, description, true);
  }
  if (at !== "refresh") return "sign_in_failed";
  return error === "invalid_grant" ? "spent" : "unavailable";
}
