// SPDX-License-Identifier: Apache-2.0
/** The sign-in kit's core on fetch's `Request` and `Response` (contract §13): the frameworks' adapters call it. */

import { APIKeysUnavailable, isApiKey } from "../api-keys.js";
import { b64url, hex, random, sameText, sha256, text, unb64url } from "../bytes.js";
import type { Principal } from "../principal.js";
import { InvalidToken, KeysUnavailable, PermissionsUnavailable, bearer } from "../tokens.js";
import { clearedNames, cookieNames, joinSession, parseCookies, readable, setCookie, splitSession, type CookieNames } from "./cookies.js";
import { errorPageHeaders, errorPageHtml } from "./page.js";
import { Realm, Unavailable } from "./realm.js";
import {
  ERRORS, OTHER_ERRORS, addPending, authorizationParameters, callbackError, isNavigation, isPage, organisationOk, pendingText,
  returnToOk, sameSite, takePending, tokenError, type Again, type ErrorCode, type Pending, type RefusalCode, type RefreshOutcome,
} from "./rules.js";
import { PENDING_INFO, SESSION_INFO, deriveKey, open, seal, type SealKey } from "./seal.js";
import { Session, type Organisation } from "./session.js";
import type { Settings } from "./settings.js";
import { locks } from "./store.js";

const SESSION_SECONDS = 12 * 3600;
const REFRESH_BELOW_SECONDS = 30;
const PENDING_COOKIE_SECONDS = 600;
const RETRY_COOKIE_SECONDS = 5;
const KEEP_SECONDS = 15;
const KEEP_AT_MOST = 1000;
const MAX_FORM_BYTES = 64 * 1024;
/** What the middleware's session for the rest of the request belongs to: a cookie's value does not open as one. */
export const HANDED = "x-matura-session";

/** What a route asks of the person. */
export interface RequireOptions {
  /** A permission the person needs. */
  permission?: string;
  /** The person must have signed in with a second factor. An API key is refused. */
  stepUp?: boolean;
  /** Also accept `Authorization: Bearer`, for agents and scripts, and API keys where the kit has `apiKeys`; the cookie is then not looked at. */
  bearer?: boolean;
}

interface Contents {
  v: 1;
  id: string;
  iat: number;
  end: number;
  exp: number;
  at: string;
  rt: string;
  rexp: number;
  sid: string;
  h?: string;
}

/** What came of a refresh token, kept for requests that still carry it. */
interface Kept {
  contents?: Contents;
  ended?: "signed_out" | "spent";
  at: number;
}

interface Detail {
  permission?: string;
  /** Query of the sign-in that helps. */
  signIn?: Record<string, string>;
  returnTo?: string;
  /** Another status than the code's own. */
  status?: number;
}

/** Why a request was refused: `code` is the one of contract §13. */
export class SignInRefused extends Error {
  readonly status: number;
  constructor(readonly code: RefusalCode, readonly detail: Detail = {}) {
    super(`refused: ${code}`);
    this.name = "SignInRefused";
    this.status = detail.status ?? (code in ERRORS ? ERRORS[code as ErrorCode][0] : OTHER_ERRORS[code as keyof typeof OTHER_ERRORS]);
  }
}

/** An answer that is no refusal, from deep inside. */
class Answer extends Error {
  constructor(readonly response: Response) {
    super("answered");
  }
}

/** One request, and the cookies its answer will set. */
export class Context {
  readonly cookies: Map<string, string>;
  readonly set = new Map<string, string>();
  /** Whether a refusal is a page, else JSON. */
  page: boolean;
  bearer = false;
  /** The middleware has refreshed the session already, and this is what it handed on. */
  handed: string | undefined;

  constructor(readonly method: string, readonly url: URL, readonly headers: Headers) {
    this.cookies = parseCookies(headers.get("cookie"));
    this.page = isNavigation(method, headers);
  }

  static of(request: Request): Context {
    return new Context(request.method, new URL(request.url), request.headers);
  }
}

/** The claims of a token that came from the realm itself or from a sealed value; it is verified before it counts. */
function claimsOf(token: string): Record<string, unknown> {
  try {
    const claims: unknown = JSON.parse(text(unb64url(token.split(".")[1] ?? "")!));
    return claims && typeof claims === "object" ? (claims as Record<string, unknown>) : {};
  } catch {
    return {};
  }
}

const str = (v: unknown): string => (typeof v === "string" ? v : "");

function redirect(to: string): Response {
  return new Response(null, { status: 303, headers: { location: to } });
}

export class Core {
  readonly realm: Realm;
  readonly names: CookieNames;
  private readonly processLock = locks();
  private readonly kept = new Map<string, Kept>();
  private derived: Promise<{ session: SealKey[]; pending: SealKey[] }> | undefined;

  constructor(readonly settings: Settings) {
    this.realm = new Realm(settings);
    this.names = cookieNames(settings.appUrl);
  }

  now(): number {
    return Math.floor(this.settings.now?.() ?? Date.now() / 1000);
  }

  private async keys(use: "session" | "pending"): Promise<SealKey[]> {
    const all = (info: string) => Promise.all(this.settings.secrets.map((s) => deriveKey(s, info)));
    this.derived ??= Promise.all([all(SESSION_INFO), all(PENDING_INFO)]).then(([session, pending]) => ({ session, pending }));
    return (await this.derived)[use];
  }

  // --- answers ---

  signInUrl(query: Record<string, string> = {}): string {
    const q = new URLSearchParams(query).toString();
    return `${this.settings.prefix}/sign-in${q ? `?${q}` : ""}`;
  }

  /** The address of the request, to come back to. */
  here(ctx: Context): string {
    const at = ctx.url.pathname + ctx.url.search;
    return returnToOk(at) ? at : this.settings.afterSignIn;
  }

  cookie(ctx: Context, name: string, value: string, maxAge: number): void {
    ctx.set.set(name, setCookie(this.names, name, value, maxAge));
  }

  clearSession(ctx: Context): void {
    for (const name of clearedNames(this.names, ctx.cookies)) this.cookie(ctx, name, "", 0);
  }

  /** The answer with the cookies of this request. */
  finish(ctx: Context, response: Response, own = false): Response {
    if (!own && ctx.set.size === 0) return response;
    const out = new Response(response.body, response); // the headers of an answer from elsewhere may not be writable
    out.headers.set("cache-control", "no-store");
    for (const c of ctx.set.values()) out.headers.append("set-cookie", c);
    return out;
  }

  /** Run one request and turn a refusal into its answer. */
  async answer(ctx: Context, run: () => Promise<Response>, own: boolean): Promise<Response> {
    try {
      return this.finish(ctx, await run(), own);
    } catch (err) {
      return this.finish(ctx, await this.refusal(ctx, err), true);
    }
  }

  private async refusal(ctx: Context, err: unknown): Promise<Response> {
    if (err instanceof Answer) return err.response;
    let refused: SignInRefused;
    if (err instanceof SignInRefused) refused = err;
    else if (err instanceof Unavailable) {
      this.realm.log(err.message);
      refused = new SignInRefused("unavailable");
    } else throw err;
    const { code, status, detail } = refused;
    const headers: Record<string, string> = { "matura-error": code };
    if (code === "unavailable") headers["retry-after"] = "5";
    if (code === "invalid_token") headers["www-authenticate"] = 'Bearer realm="matura", error="invalid_token"';
    // RFC 9470: a program cannot be sent to sign in, but is told what its token lacks
    if (code === "step_up_required" && ctx.bearer) {
      headers["www-authenticate"] = 'Bearer realm="matura", error="insufficient_user_authentication", acr_values="2"';
    }
    const signIn = !ctx.bearer && (code === "signed_out" || code === "step_up_required");
    if (ctx.page && signIn) {
      return redirect(this.signInUrl({ ...detail.signIn, ...(detail.returnTo ? { return_to: detail.returnTo } : {}) }));
    }
    if (ctx.page && code in ERRORS) return this.errorPage(code as ErrorCode, headers);
    return Response.json({
      error: code,
      ...(detail.permission ? { permission: detail.permission } : {}),
      ...(signIn ? { sign_in_url: this.signInUrl(detail.signIn) } : {}),
    }, { status, headers });
  }

  private async errorPage(code: ErrorCode, headers: Record<string, string>): Promise<Response> {
    const [status, message] = ERRORS[code];
    const page = {
      status, text: message, signInUrl: this.signInUrl(), chooseOrganisationUrl: this.signInUrl({ organisation: "@choose" }),
      portalUrl: this.settings.portalUrl || null,
    };
    const own = await this.settings.errorPage?.(code, page);
    const out = own
      ? new Response(own.body, { status: own.status === 200 ? status : own.status, headers: own.headers })
      : new Response(errorPageHtml(code, this.settings.prefix!, page.portalUrl), { status, headers: await errorPageHeaders() });
    out.headers.set("x-frame-options", "DENY");
    for (const [k, v] of Object.entries(headers)) out.headers.set(k, v);
    return out;
  }

  // --- the session's contents ---

  private async stored<T>(what: Promise<T>): Promise<T> {
    try {
      return await what;
    } catch (err) {
      throw new Unavailable(`the session store failed: ${(err as Error)?.message}`);
    }
  }

  /** The request's session; undefined when there is none, it does not open or it is over. */
  async load(ctx: Context): Promise<Contents | undefined> {
    const { store } = this.settings;
    let opened: { text: string } | undefined;
    let half: string | undefined;
    if (ctx.handed !== undefined && ctx.handed !== "=") {
      opened = await open(await this.keys("session"), HANDED, ctx.handed);
    } else {
      const value = joinSession(this.names.session, ctx.cookies);
      if (!value || !readable(this.names, ctx.cookies)) return undefined;
      if (store) {
        const m = /^v1\.s\.([A-Za-z0-9_-]{22})\.([A-Za-z0-9_-]{43})$/.exec(value);
        if (!m) return undefined;
        half = m[2]!;
        const record = await this.stored(store.get(m[1]!));
        opened = record ? await open(await this.keys("session"), `matura-store:${m[1]}`, record) : undefined;
      } else {
        opened = await open(await this.keys("session"), this.names.session, value);
      }
    }
    if (!opened) return undefined;
    const c = JSON.parse(opened.text) as Contents;
    if (c.v !== 1) return undefined;
    if (half !== undefined && !sameText(c.h ?? "", hex(await sha256(half)))) return undefined;
    const now = this.now();
    return now >= c.end || (now >= c.exp && c.rexp !== 0 && now >= c.rexp) ? undefined : c;
  }

  /** Write the session: into the cookies, or the store. `half` is the second part of a new stored session's cookie. */
  private async save(ctx: Context, c: Contents, half?: string): Promise<void> {
    const { store } = this.settings;
    const key = (await this.keys("session"))[0]!;
    const age = c.end - this.now();
    if (store) {
      const record = half ? { ...c, h: hex(await sha256(half)) } : c;
      await this.stored(store.set(c.id, c.sid, await seal(key, `matura-store:${c.id}`, JSON.stringify(record)), age));
      if (half) this.write(ctx, new Map([[this.names.session, `v1.s.${c.id}.${half}`]]), age);
      return;
    }
    const parts = splitSession(this.names.session, await seal(key, this.names.session, JSON.stringify(c)));
    if (!parts) throw new SignInRefused("session_too_large");
    this.write(ctx, parts, age);
  }

  private write(ctx: Context, parts: Map<string, string>, age: number): void {
    for (const name of clearedNames(this.names, ctx.cookies, parts)) this.cookie(ctx, name, "", 0);
    for (const [name, value] of parts) this.cookie(ctx, name, value, age);
  }

  /** The session for the rest of the request, from the middleware to a page (see {@link HANDED}). */
  async sealForRequest(c: Contents): Promise<string> {
    return seal((await this.keys("session"))[0]!, HANDED, JSON.stringify(c));
  }

  /** The tokens of a 200 from the token endpoint; undefined when it lacks one. */
  private tokens(body: string | null): Pick<Contents, "at" | "exp" | "rt" | "rexp" | "sid"> | undefined {
    let t: Record<string, unknown> | null;
    try {
      t = JSON.parse(body ?? "") as Record<string, unknown> | null;
    } catch {
      return undefined;
    }
    const [at, rt] = [str(t?.["access_token"]), str(t?.["refresh_token"])];
    const { exp, sid } = claimsOf(at);
    if (!at || !rt || typeof exp !== "number") return undefined;
    const life = Number(t?.["refresh_expires_in"]);
    return { at, exp: Math.floor(exp), rt, rexp: life > 0 ? this.now() + Math.floor(life) : 0, sid: str(sid) };
  }

  /** The verified caller of a token; undefined when the verifier refuses it. */
  private async verified(token: string): Promise<Principal | undefined> {
    try {
      return await (await this.realm.verifier()).verify(token);
    } catch (err) {
      if (err instanceof InvalidToken) return undefined;
      if (err instanceof KeysUnavailable || err instanceof PermissionsUnavailable) throw new Unavailable(err.message);
      throw err;
    }
  }

  private async byApiKey(key: string): Promise<Principal | null> {
    try {
      return await this.settings.apiKeys!.verify(key);
    } catch (err) {
      if (err instanceof APIKeysUnavailable) throw new Unavailable(err.message);
      throw err;
    }
  }

  // --- refreshing ---

  private async lock(id: string): Promise<() => Promise<void>> {
    const { store } = this.settings;
    const release = store ? await this.stored(store.lock(id)) : await this.processLock(id);
    return async () => {
      try {
        await release();
      } catch (err) {
        this.realm.log(`the session store did not release a lock: ${(err as Error)?.message}`);
      }
    };
  }

  /** Keep what came of a refresh token, for requests that are still on their way with it. Without a store only. */
  private async keep(token: string, result: Omit<Kept, "at">): Promise<void> {
    if (this.settings.store) return;
    const key = hex(await sha256(token));
    this.kept.delete(key); // to the end of the order
    this.kept.set(key, { ...result, at: this.now() });
    for (const [k, v] of this.kept) {
      if (this.kept.size <= KEEP_AT_MOST && this.now() - v.at < KEEP_SECONDS) break;
      this.kept.delete(k);
    }
  }

  /** The newest session known for this one, or how it ended. Its lock is held. */
  private async newest(c: Contents): Promise<{ contents: Contents; ended?: Kept["ended"] }> {
    for (let contents = c; ;) {
      const kept = this.kept.get(hex(await sha256(contents.rt)));
      if (!kept || this.now() - kept.at >= KEEP_SECONDS) return { contents };
      if (!kept.contents) return { contents, ended: kept.ended };
      contents = kept.contents;
    }
  }

  /**
   * New tokens for `organisation`. A `principal` is missing when the keys could not be read: the refresh token is used, so
   * the new contents are kept, and they are verified at the next request.
   */
  private async refresh(c: Contents, organisation: string): Promise<{ contents: Contents; principal?: Principal } | { outcome: RefreshOutcome | "signed_out" }> {
    const r = await this.realm.post("token_endpoint", {
      grant_type: "refresh_token", refresh_token: c.rt, ...(organisation ? { matura_tenant: organisation } : {}),
    });
    if (r.status !== 200) {
      const outcome = tokenError(r.status, r.body, "refresh");
      if (outcome === "spent") await this.keep(c.rt, { ended: "spent" });
      return { outcome };
    }
    const ended = async () => {
      await this.keep(c.rt, { ended: "signed_out" });
      return { outcome: "signed_out" as const };
    };
    const tokens = this.tokens(r.body);
    if (!tokens) return ended();
    const claims = claimsOf(tokens.at);
    const mine = claims["sub"] === claimsOf(c.at)["sub"]
      && (!organisation || claims["tid"] === organisation || claims["tenant"] === organisation);
    if (!mine) return ended();
    const contents = { ...c, ...tokens };
    try {
      const principal = await this.verified(tokens.at);
      if (!principal) return await ended();
      if (await this.gone(c)) return { outcome: "signed_out" };
      await this.keep(c.rt, { contents });
      return { contents, principal };
    } catch (err) {
      if (!(err instanceof Unavailable)) throw err;
      this.realm.log(err.message);
      if (await this.gone(c)) return { outcome: "signed_out" };
      await this.keep(c.rt, { contents });
      return { contents };
    }
  }

  /** Whether a back-channel logout, which takes no lock, deleted the stored session while it was refreshed. */
  private async gone(c: Contents): Promise<boolean> {
    const { store } = this.settings;
    return store !== undefined && !(await this.stored(store.get(c.id)));
  }

  private signedOut(ctx: Context, signIn: Record<string, string> = {}): SignInRefused {
    return new SignInRefused("signed_out", { signIn, returnTo: this.here(ctx) });
  }

  /** End a session here: its record in the store and its cookies. */
  private async end(ctx: Context, c: Contents): Promise<void> {
    if (this.settings.store) await this.stored(this.settings.store.delete(c.id));
    this.clearSession(ctx);
  }

  private toSession(principal: Principal, token: string, exp: number): Session {
    return new Session(principal, token, new Date(exp * 1000), (t, current) => this.organisationsOf(t, current));
  }

  /** The request's session with a verified token, refreshed when it is due; `contents` is new when it was. */
  async current(ctx: Context): Promise<{ session: Session; refreshed?: Contents }> {
    const held = ctx.handed === "-" ? undefined : await this.load(ctx);
    if (!held) {
      this.clearSession(ctx);
      throw this.signedOut(ctx);
    }
    const good = async (c: Contents, principal?: Principal) =>
      principal && { session: this.toSession(principal, c.at, c.exp) };
    if (ctx.handed !== undefined) {
      const now = await good(held, await this.verified(held.at));
      if (!now) throw this.signedOut(ctx);
      return now;
    }
    const due = (c: Contents) => c.exp - this.now() < REFRESH_BELOW_SECONDS;
    const at = due(held) ? undefined : await good(held, await this.verified(held.at));
    if (at) return at;

    const release = await this.lock(held.id);
    try {
      let c: Contents | undefined;
      if (this.settings.store) c = await this.load(ctx);
      else {
        const newest = await this.newest(held);
        if (newest.ended === "spent") return await this.spent(ctx, held);
        c = newest.ended ? undefined : newest.contents;
        // nothing runs in an organisation its sender did not see
        if (c && claimsOf(c.at)["tid"] !== claimsOf(held.at)["tid"]) return await this.spent(ctx, held);
      }
      if (!c) {
        this.clearSession(ctx);
        throw this.signedOut(ctx);
      }
      if (c.at !== held.at && !due(c)) {
        const now = await good(c, await this.verified(c.at));
        if (now) {
          if (!this.settings.store) await this.save(ctx, c);
          return { ...now, refreshed: c };
        }
      }
      return await this.refreshed(ctx, c);
    } finally {
      await release();
    }
  }

  private async refreshed(ctx: Context, c: Contents): Promise<{ session: Session; refreshed?: Contents }> {
    const organisation = str(claimsOf(c.at)["tid"]);
    const r = await this.refresh(c, organisation);
    if ("contents" in r) {
      try {
        await this.save(ctx, r.contents);
      } catch (err) {
        if (err instanceof SignInRefused) this.clearSession(ctx);
        throw err;
      }
      if (!r.principal) throw new SignInRefused("unavailable");
      return { session: this.toSession(r.principal, r.contents.at, r.contents.exp), refreshed: r.contents };
    }
    switch (r.outcome) {
      case "spent":
        return this.spent(ctx, c);
      case "signed_out":
      case "session_expired":
        await this.end(ctx, c);
        throw this.signedOut(ctx, r.outcome === "session_expired" ? { organisation } : {});
      case "step_up_required":
        throw this.stepUp(ctx, organisation);
      case "unavailable": {
        const principal = this.now() < c.exp ? await this.verified(c.at) : undefined;
        if (!principal) throw new SignInRefused("unavailable");
        return { session: this.toSession(principal, c.at, c.exp) };
      }
      default:
        throw new SignInRefused(r.outcome);
    }
  }

  /** The refresh token was used before, perhaps by another process whose answer is on its way with the new cookie. */
  private async spent(ctx: Context, c: Contents): Promise<never> {
    if (this.settings.store || (ctx.page && ctx.cookies.has(this.names.retry))) {
      await this.end(ctx, c);
      if (ctx.cookies.has(this.names.retry)) this.cookie(ctx, this.names.retry, "", 0);
      throw this.signedOut(ctx);
    }
    if (!ctx.page) throw this.signedOut(ctx);
    this.cookie(ctx, this.names.retry, "1", RETRY_COOKIE_SECONDS);
    throw new Answer(redirect(this.here(ctx)));
  }

  private stepUp(ctx: Context, organisation: string): SignInRefused {
    const signIn = { step_up: "1", ...(organisation ? { organisation } : {}) };
    return new SignInRefused("step_up_required", { signIn, returnTo: this.here(ctx) });
  }

  // --- protecting ---

  /** The steps of `require` (contract §13.4). */
  async check(ctx: Context, need: RequireOptions): Promise<{ session: Session; refreshed?: Contents }> {
    const authorization = ctx.headers.get("authorization");
    let got: { session: Session; refreshed?: Contents };
    if (need.bearer && authorization !== null && /^bearer(?:\s|$)/i.test(authorization)) {
      ctx.bearer = true;
      ctx.page = false;
      const token = /\s\S/.test(authorization) ? bearer(authorization) : "";
      const byKey = this.settings.apiKeys && isApiKey(token);
      const principal = byKey ? await this.byApiKey(token) : await this.verified(token);
      if (!principal) throw new SignInRefused("invalid_token");
      if (!principal.tenantId) throw new SignInRefused("no_organisation");
      // a key is not handed on: another service must not get it as if it were a token
      got = { session: principal.apiKey
        ? new Session(principal, "", principal.apiKey.expiresAt, () => Promise.reject(new SignInRefused("key_not_allowed")))
        : this.toSession(principal, token, Number(principal.claims["exp"])) };
    } else {
      if (!["GET", "HEAD", "OPTIONS"].includes(ctx.method) && !sameSite(ctx.headers, this.settings.appUrl)) {
        throw new SignInRefused("cross_site");
      }
      got = await this.current(ctx);
    }
    this.demand(ctx, got.session.principal, need);
    return got;
  }

  demand(ctx: Context, principal: Principal, need: RequireOptions): void {
    if (need.permission !== undefined && !this.may(principal, need.permission)) {
      throw new SignInRefused("forbidden", { permission: need.permission });
    }
    if (need.stepUp && principal.apiKey) throw new SignInRefused("key_not_allowed");
    if (need.stepUp && !principal.mfa) throw this.stepUp(ctx, principal.tenantId ?? "");
  }

  private may(principal: Principal, permission: string): boolean {
    if (principal.permsRef) {
      this.realm.log("a token carries perms_ref: give the kit rolePermissions");
      throw new SignInRefused("permissions_not_expanded");
    }
    return principal.has(permission);
  }

  // --- the kit's routes ---

  /** Answer a request for one of the kit's routes; undefined when it is for none of them. */
  async handle(request: Request): Promise<Response | undefined> {
    const ctx = Context.of(request);
    const { prefix } = this.settings;
    if (!ctx.url.pathname.startsWith(`${prefix}/`)) return undefined;
    const routes: Record<string, [method: "GET" | "POST", run: () => Promise<Response>]> = {
      "/sign-in": ["GET", () => this.signIn(ctx)],
      "/callback": ["GET", () => this.callback(ctx)],
      "/me": ["GET", () => this.me(ctx)],
      "/organisations": ["GET", () => this.organisations(ctx)],
      "/switch": ["POST", () => this.switchTo(ctx, request)],
      "/sign-out": ["POST", () => this.signOut(ctx)],
      "/backchannel-logout": ["POST", () => this.backchannelLogout(request)],
    };
    const name = ctx.url.pathname.slice(prefix.length);
    if (!Object.hasOwn(routes, name)) return undefined;
    const [method, run] = routes[name]!;
    if (name === "/sign-in" || name === "/callback") ctx.page = true;
    if (name === "/switch" || name === "/sign-out") ctx.page = isPage(ctx.method, ctx.headers, true);
    return this.answer(ctx, async () => {
      if (ctx.method !== method) {
        return Response.json({ error: "method_not_allowed" }, { status: 405, headers: { allow: method, "matura-error": "method_not_allowed" } });
      }
      if (method === "POST" && name !== "/backchannel-logout" && !sameSite(ctx.headers, this.settings.appUrl)) {
        ctx.page = false;
        throw new SignInRefused("cross_site");
      }
      return run();
    }, true);
  }

  private async pending(ctx: Context): Promise<Pending[]> {
    const opened = await open(await this.keys("pending"), this.names.signin, ctx.cookies.get(this.names.signin) ?? "");
    return opened ? (JSON.parse(opened.text) as { p: Pending[] }).p : [];
  }

  private async setPending(ctx: Context, list: Pending[]): Promise<void> {
    if (!list.length) return this.cookie(ctx, this.names.signin, "", 0);
    const value = await seal((await this.keys("pending"))[0]!, this.names.signin, pendingText(list));
    this.cookie(ctx, this.names.signin, value, PENDING_COOKIE_SECONDS);
  }

  private get redirectUri(): string {
    return `${this.settings.appUrl}${this.settings.prefix}/callback`;
  }

  private async authorize(ctx: Context, list: Pending[], asked: Pick<Pending, "r" | "o" | "u" | "n">): Promise<Response> {
    const to = new URL(await this.realm.forBrowser("authorization_endpoint"));
    const now = this.now();
    const p: Pending = { s: b64url(random(32)), c: b64url(random(48)), r: asked.r, o: asked.o, u: asked.u, n: asked.n, t: now };
    for (const [k, v] of await authorizationParameters(this.settings.clientId, this.redirectUri, p)) to.searchParams.set(k, v);
    await this.setPending(ctx, addPending(list, p, now));
    return redirect(to.href);
  }

  private returnTo(asked: unknown): string {
    return typeof asked === "string" && returnToOk(asked) ? asked : this.settings.afterSignIn;
  }

  private async signIn(ctx: Context): Promise<Response> {
    const q = ctx.url.searchParams;
    const o = q.get("organisation") ?? "";
    if (o && !organisationOk(o)) throw new SignInRefused("not_a_member");
    return this.authorize(ctx, await this.pending(ctx), { r: this.returnTo(q.get("return_to")), o, u: q.get("step_up") === "1", n: 0 });
  }

  private async callback(ctx: Context): Promise<Response> {
    const q = ctx.url.searchParams;
    const { found: p, rest } = takePending(await this.pending(ctx), q.get("state") ?? "", this.now());
    if (!p) throw new SignInRefused("state");
    await this.setPending(ctx, rest);
    const got = await this.exchange(q, p);
    if (typeof got === "string") {
      if (got !== "again" && got !== "again_with_step_up") throw new SignInRefused(got);
      return this.authorize(ctx, rest, { r: p.r, o: p.o === "@choose" ? "" : p.o, u: p.u || got === "again_with_step_up", n: 1 });
    }
    const { store } = this.settings;
    const before = store ? await this.load(ctx) : undefined;
    await this.save(ctx, got, store && b64url(random(32)));
    if (before) await this.stored(store!.delete(before.id));
    return redirect(p.r);
  }

  /** The new session of a callback, or why there is none. */
  private async exchange(q: URLSearchParams, p: Pending): Promise<Contents | ErrorCode | Again> {
    const second = p.n > 0;
    const named = q.getAll("iss");
    if (named.length ? named.some((iss) => iss !== this.settings.issuer) : await this.realm.namesItself()) return "state";
    const error = q.get("error");
    if (error) return callbackError(error, q.get("error_description"), second);
    const code = q.get("code");
    if (!code) return "sign_in_failed";
    const r = await this.realm.post("token_endpoint", {
      grant_type: "authorization_code", code, redirect_uri: this.redirectUri, code_verifier: p.c,
    });
    if (r.status !== 200) return tokenError(r.status, r.body, second ? "second" : "first");
    const tokens = this.tokens(r.body);
    const principal = tokens && (await this.verified(tokens.at));
    if (!principal) {
      this.realm.log("the token answer has no refresh token, or its access token is not one for this client");
      return "sign_in_failed";
    }
    if (!principal.tenantId) return "no_organisation";
    if (p.u && !principal.mfa) return "step_up_failed";
    const { at, exp, rt, rexp, sid } = tokens;
    const iat = this.now();
    return { v: 1, id: b64url(random(16)), iat, end: iat + SESSION_SECONDS, exp, at, rt, rexp, sid };
  }

  /** The fields of a small form sent as application/x-www-form-urlencoded; every other body has none. */
  private async form(request: Request): Promise<(name: string) => string> {
    const type = (request.headers.get("content-type") ?? "").split(";")[0]!.trim().toLowerCase();
    if (type !== "application/x-www-form-urlencoded") return () => "";
    const decoder = new TextDecoder();
    let [read, size] = ["", 0];
    try {
      for await (const chunk of request.body ?? []) {
        size += chunk.byteLength;
        if (size > MAX_FORM_BYTES) return () => "";
        read += decoder.decode(chunk, { stream: true });
      }
    } catch {
      return () => ""; // cut off
    }
    const form = new URLSearchParams(read);
    return (name) => form.get(name) ?? "";
  }

  private done(ctx: Context, to: string, body: unknown): Response {
    return ctx.page ? redirect(to) : Response.json(body);
  }

  private async switchTo(ctx: Context, request: Request): Promise<Response> {
    const field = await this.form(request);
    const organisation = field("organisation");
    const returnTo = this.returnTo(field("return_to"));
    if (!organisationOk(organisation)) throw new SignInRefused("not_a_member");
    if (organisation.startsWith("@")) {
      const to = this.signInUrl({ organisation, return_to: returnTo });
      return this.done(ctx, to, { redirect: to });
    }
    const signedOut = () => new SignInRefused("signed_out", { signIn: { organisation }, returnTo });
    const held = await this.load(ctx);
    if (!held) {
      this.clearSession(ctx);
      throw signedOut();
    }
    const release = await this.lock(held.id);
    try {
      const newest = this.settings.store ? { contents: await this.load(ctx) } : await this.newest(held);
      const c = newest.contents;
      if (!c || ("ended" in newest && newest.ended)) {
        if (!("ended" in newest) || newest.ended !== "spent") this.clearSession(ctx);
        throw signedOut();
      }
      const r = await this.refresh(c, organisation);
      if ("contents" in r) {
        try {
          await this.save(ctx, r.contents);
        } catch (err) {
          if (err instanceof SignInRefused) this.clearSession(ctx);
          throw err;
        }
        if (!r.principal) throw new SignInRefused("unavailable");
        return this.done(ctx, returnTo, { organisation: { id: r.principal.tenantId, slug: r.principal.tenantSlug } });
      }
      switch (r.outcome) {
        case "step_up_required":
          throw new SignInRefused("step_up_required", { signIn: { step_up: "1", organisation }, returnTo });
        case "spent":
          if (this.settings.store) await this.end(ctx, c);
          throw signedOut();
        case "signed_out":
        case "session_expired":
          await this.end(ctx, c);
          throw signedOut();
        default:
          throw new SignInRefused(r.outcome);
      }
    } finally {
      await release();
    }
  }

  private async signOut(ctx: Context): Promise<Response> {
    const { appUrl, afterSignOut, clientId, issuer, signOut, store } = this.settings;
    let to = afterSignOut;
    const held = await this.load(ctx);
    if (held) {
      const release = await this.lock(held.id);
      try {
        const { contents: c, ended } = store ? { contents: await this.load(ctx), ended: undefined } : await this.newest(held);
        if (c && ended !== "signed_out") {
          if (signOut === "app") {
            if (!ended) await this.realm.post("revocation_endpoint", { token: c.rt, token_type_hint: "refresh_token" });
          } else {
            // a spent token ends nothing: another process holds the one that would
            const { status } = ended ? { status: null } : await this.realm.post("end_session_endpoint", { refresh_token: c.rt });
            if (status === null || status < 200 || status > 299) {
              // the browser ends the session there itself; without discovery, at Keycloak's own address
              const at = new URL(await this.realm.forBrowser("end_session_endpoint").catch(() => `${issuer}/protocol/openid-connect/logout`));
              at.searchParams.set("client_id", clientId);
              at.searchParams.set("post_logout_redirect_uri", appUrl + afterSignOut);
              to = at.href;
            }
          }
          await this.keep(c.rt, { ended: "signed_out" });
          if (store) await this.stored(store.delete(c.id));
        }
      } finally {
        await release();
      }
    }
    this.clearSession(ctx);
    return this.done(ctx, to, { redirect: to });
  }

  private async me(ctx: Context): Promise<Response> {
    const { principal: p } = (await this.current(ctx)).session;
    const asked = ctx.url.searchParams.getAll("permission");
    if (asked.length > 20) throw new SignInRefused("too_many_permissions");
    return Response.json({
      user: { id: p.userId, email: p.email, name: p.name ?? "" },
      organisation: { id: p.tenantId, slug: p.tenantSlug },
      organisation_roles: p.tenantRoles,
      roles: p.roles,
      ...(p.claims["perms_ref"] ? { permissions_ref: true } : { permissions: p.permissions }),
      step_up: p.mfa,
      portal_url: this.settings.portalUrl || null,
      ...(asked.length ? { allowed: Object.fromEntries(asked.map((name) => [name, this.may(p, name)])) } : {}),
    });
  }

  private async organisations(ctx: Context): Promise<Response> {
    if (!this.settings.maturaUrl) throw new SignInRefused("not_found");
    const { session } = await this.current(ctx);
    return Response.json({ organisations: await session.organisations() });
  }

  private async organisationsOf(token: string, current: string | null): Promise<Organisation[]> {
    const { maturaUrl } = this.settings;
    if (!maturaUrl) throw new Error("matura sign-in: organisations() needs maturaUrl (MATURA_URL)");
    let items: Record<string, unknown>[];
    try {
      const r = await this.realm.fetch(`${maturaUrl}/v1/me/tenants`, { headers: { accept: "application/json", authorization: `Bearer ${token}` } });
      if (!r.ok) throw new Error(`HTTP ${r.status}`);
      items = ((await r.json()) as { items: typeof items }).items;
      if (!Array.isArray(items)) throw new Error("no items");
    } catch (err) {
      this.realm.log(`cannot read the person's organisations: ${(err as Error).message}`);
      throw new SignInRefused("unavailable");
    }
    return items.map((o) => ({
      id: str(o["id"]), slug: str(o["slug"]), name: str(o["name"]), selectable: o["selectable"] === true,
      reason: str(o["reason"]) || null, requires_mfa: o["requires_mfa"] === true, current: o["id"] === current,
    }));
  }

  private async backchannelLogout(request: Request): Promise<Response> {
    const { store } = this.settings;
    if (!store) throw new SignInRefused("not_found");
    const token = (await this.form(request))("logout_token");
    let sid: string;
    try {
      sid = await (await this.realm.verifier()).verifyLogoutToken(token);
    } catch (err) {
      if (err instanceof KeysUnavailable) throw new Unavailable(err.message);
      if (!(err instanceof InvalidToken)) throw err;
      this.realm.log(`back-channel logout refused: ${err.message}`);
      throw new SignInRefused("invalid_token", { status: 400 });
    }
    await this.stored(store.deleteBySid(sid));
    return new Response(null, { status: 200 });
  }
}
