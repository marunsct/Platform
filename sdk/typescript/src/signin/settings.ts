// SPDX-License-Identifier: Apache-2.0
/** The kit's settings, checked before anything is served (contract §13.1). */

import { apiKeys, type ApiKeys } from "../api-keys.js";
import { unb64url, type Bytes } from "../bytes.js";
import type { Revocations } from "../revocations.js";
import type { RolePermissions } from "../tokens.js";
import { returnToOk, type ErrorCode } from "./rules.js";
import type { SessionStore } from "./store.js";

/** What the page for a refusal shows; the links are paths of this app, but for the portal's. */
export interface ErrorPage {
  status: number;
  text: string;
  signInUrl: string;
  chooseOrganisationUrl: string;
  portalUrl: string | null;
}

/** Next.js's own functions, from `next/headers`, `next/navigation` and `next/server`: the SDK does not depend on Next.js. */
export interface NextFunctions {
  headers: () => Headers | Promise<Headers>;
  redirect: (url: string) => never;
  NextResponse: { next(init: { request: { headers: Headers } }): Response };
}

export interface SignInOptions {
  /** `MATURA_ISSUER`: the realm's address, as in tokens: `https://id.example.com/realms/matura`. */
  issuer: string;
  /** `MATURA_ISSUER_INTERNAL`: where this backend reaches the realm, when that is another address (containers). */
  internalIssuer?: string;
  /** `MATURA_CLIENT_ID`, else `MATURA_AUDIENCE`: the app's client. */
  clientId: string;
  /** `MATURA_CLIENT_SECRET`; empty for a public client. */
  clientSecret?: string;
  /** `MATURA_APP_URL`: the app's own origin, as the browser sees it. https, or http on localhost. */
  appUrl: string;
  /** `MATURA_SESSION_SECRET`: base64 of 32 bytes or more. Several, separated by commas: the first seals, all open. */
  sessionSecret: string;
  /** `MATURA_URL`: where this backend reaches maturad, for the person's organisations. */
  maturaUrl?: string;
  /** `MATURA_PORTAL_URL`: the portal's address for the browser; default `<maturaUrl>/portal/`. */
  portalUrl?: string;
  /** Where the kit's routes are; default `/auth`. */
  prefix?: string;
  /** Where a sign-in ends that names no page; default `/`. */
  afterSignIn?: string;
  /** Where a sign-out ends; default `/`. The manifest's `auth.post_logout_redirect_uris` has it. */
  afterSignOut?: string;
  /** `everywhere` (default) ends the person's Matura session, `app` only this app's. */
  signOut?: "everywhere" | "app";
  /** Keep sessions on the server; by default they are in an encrypted cookie. */
  store?: SessionStore;
  /** Your own page for a refusal. A status of 200 becomes the code's; the headers `Matura-Error` and `Cache-Control` are the kit's. */
  errorPage?: (code: ErrorCode, page: ErrorPage) => Response | Promise<Response>;
  /** For the verifier: refuse revoked tokens before they expire. */
  revocations?: Revocations;
  /** For the verifier: the permissions of a token with over 40 of them. */
  rolePermissions?: RolePermissions;
  /**
   * Makes routes with `bearer` take API keys too: `apiKeys(client, app)`. From the environment when `MATURA_URL` and
   * `MATURA_APP_SECRET` (the app's own secret) are set; `MATURA_APP` is the app's slug when that is not its client id.
   */
  apiKeys?: ApiKeys;
  /** Next.js: `{ headers, redirect, NextResponse }`. */
  next?: NextFunctions;
  /** Gets why something did not work, never a token, code or cookie; default `console.warn`. */
  log?: (message: string) => void;
  /** Current time in Unix seconds, for tests. */
  now?: () => number;
  /** `fetch` implementation (default: the global one). */
  fetch?: typeof fetch;
}

/** The options, checked and filled in. */
export interface Settings extends SignInOptions {
  internalIssuer: string;
  clientSecret: string;
  secrets: Bytes[];
  maturaUrl: string;
  portalUrl: string;
  prefix: string;
  afterSignIn: string;
  afterSignOut: string;
  signOut: "everywhere" | "app";
}

const ENVIRONMENT = {
  issuer: ["MATURA_ISSUER"], internalIssuer: ["MATURA_ISSUER_INTERNAL"], clientId: ["MATURA_CLIENT_ID", "MATURA_AUDIENCE"],
  clientSecret: ["MATURA_CLIENT_SECRET"], appUrl: ["MATURA_APP_URL"], sessionSecret: ["MATURA_SESSION_SECRET"],
  maturaUrl: ["MATURA_URL"], portalUrl: ["MATURA_PORTAL_URL"],
} as const;

/** The options that have a name in the environment. */
export function optionsFromEnv(env: Record<string, string | undefined>): SignInOptions {
  const out: Record<string, string> = {};
  for (const [option, names] of Object.entries(ENVIRONMENT)) out[option] = names.map((n) => env[n]).find(Boolean) ?? "";
  const made = out as unknown as SignInOptions;
  const secret = env["MATURA_APP_SECRET"];
  if (made.maturaUrl && made.clientId && secret) {
    made.apiKeys = apiKeys({ baseUrl: made.maturaUrl, clientId: made.clientId, clientSecret: secret }, env["MATURA_APP"] || made.clientId);
  }
  return made;
}

function bad(option: string, why: string): never {
  const env = (ENVIRONMENT as Record<string, readonly string[]>)[option];
  throw new Error(`matura sign-in: ${option}${env ? ` (${env[0]})` : ""} ${why}`);
}

function isLocalhost(host: string): boolean {
  return host === "localhost" || host.endsWith(".localhost") || host === "127.0.0.1" || host === "[::1]";
}

/** The app's origin; throws unless `value` is one, on https or on this computer. */
export function readAppUrl(value: string): string {
  const url = /^https?:\/\/[^/\\?#@\s]+\/?$/i.test(value) && URL.canParse(value) ? new URL(value) : undefined;
  if (!url) return bad("appUrl", "must be the app's origin, such as https://notes.example.com or http://localhost:8000");
  if (url.protocol !== "https:" && !isLocalhost(url.hostname)) bad("appUrl", "must be https, or http on localhost");
  return url.origin;
}

/** The session secrets, the one that seals first. */
export function readSecrets(value: string): Bytes[] {
  return value.split(",").map((entry) => {
    const text = entry.trim().replace(/=+$/, "").replaceAll("+", "-").replaceAll("/", "_");
    const bytes = unb64url(text);
    if (!bytes) return bad("sessionSecret", "is not base64; make one with: openssl rand -base64 32");
    if (bytes.length < 32) return bad("sessionSecret", "needs 32 bytes or more; make one with: openssl rand -base64 32");
    return bytes;
  });
}

function readAddress(option: string, value: string | undefined, local = false): string {
  if (!value) return "";
  const url = URL.canParse(value) ? new URL(value) : undefined;
  if (!url || !/^https?:$/.test(url.protocol) || url.search || url.hash) return bad(option, "must be an https address");
  if (local && url.protocol !== "https:" && !isLocalhost(url.hostname)) bad(option, "must be https, or http on localhost");
  return value.replace(/\/+$/, "");
}

export function readSettings(o: SignInOptions): Settings {
  if (!globalThis.crypto?.subtle) throw new Error("matura sign-in: WebCrypto is missing; use Node.js 20 or newer");
  for (const name of ["issuer", "clientId", "appUrl", "sessionSecret"] as const) if (!o[name]) bad(name, "is missing");
  const maturaUrl = readAddress("maturaUrl", o.maturaUrl);
  const prefix = o.prefix ?? "/auth";
  if (!/^(?:\/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)+$/.test(prefix)) bad("prefix", "must be a path such as /auth");
  const path = (option: "afterSignIn" | "afterSignOut"): string => {
    const value = o[option] ?? "/";
    return returnToOk(value) ? value : bad(option, "must be a path of the app, starting with one /");
  };
  if (o.signOut !== undefined && o.signOut !== "everywhere" && o.signOut !== "app") bad("signOut", 'must be "everywhere" or "app"');
  return {
    ...o,
    issuer: readAddress("issuer", o.issuer, true),
    internalIssuer: readAddress("internalIssuer", o.internalIssuer),
    clientSecret: o.clientSecret ?? "",
    appUrl: readAppUrl(o.appUrl),
    secrets: readSecrets(o.sessionSecret),
    maturaUrl,
    portalUrl: o.portalUrl ? (readAddress("portalUrl", o.portalUrl), o.portalUrl) : maturaUrl && `${maturaUrl}/portal/`,
    prefix,
    afterSignIn: path("afterSignIn"),
    afterSignOut: path("afterSignOut"),
    signOut: o.signOut ?? "everywhere",
  };
}
