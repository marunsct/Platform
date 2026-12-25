// SPDX-License-Identifier: Apache-2.0
/**
 * The sign-in kit: signs people in to a web app through Matura and keeps their session, with no token in the browser
 * (contract §13). `@matura/sdk/signin` uses fetch's `Request` and `Response` and WebCrypto only, so it runs in Node.js 20
 * and newer and where Next.js runs its middleware.
 */

import { returnToOk, type ErrorCode, type RefusalCode } from "./rules.js";
import { Context, Core, HANDED, SignInRefused, type RequireOptions } from "./kit.js";
import { PATH, absolute, protection, type Protect } from "./next.js";
import { addCookies, sendResponse, toRequest, type NodeHandler, type NodeRequest, type NodeResponse } from "./node.js";
import { Unavailable } from "./realm.js";
import { Session, type Organisation } from "./session.js";
import { optionsFromEnv, readSettings, type ErrorPage, type NextFunctions, type SignInOptions } from "./settings.js";
import { memoryStore, type SessionStore } from "./store.js";

export { Session, SignInRefused, memoryStore };
export type {
  ErrorCode, ErrorPage, NextFunctions, NodeHandler, NodeRequest, NodeResponse, Organisation, Protect, RefusalCode, RequireOptions,
  SessionStore, SignInOptions,
};

const env = (): Record<string, string | undefined> => globalThis.process?.env ?? {};

/** One per app and process; see {@link createSignIn}. */
export class SignIn {
  readonly #options: SignInOptions;
  #made: Core | undefined;

  constructor(options: SignInOptions) {
    this.#options = options;
    // a build of Next.js loads the app's modules on a machine that has no settings; they are read at the first use then
    if (env()["NEXT_PHASE"] !== "phase-production-build") this.#made = new Core(readSettings(options));
  }

  get #core(): Core {
    return (this.#made ??= new Core(readSettings(this.#options)));
  }

  /** Where the kit's routes are. */
  get prefix(): string {
    return this.#core.settings.prefix;
  }

  /** Answer a request for one of the kit's routes; undefined when it is for none of them. */
  handle(request: Request): Promise<Response | undefined> {
    return this.#core.handle(request);
  }

  /**
   * Who sent a request to one of the app's own routes: the session, and `Set-Cookie` values that the answer must carry
   * (with `Cache-Control: no-store`), or the answer that refuses it. {@link withSession} does both.
   */
  async authenticate(request: Request, need: RequireOptions = {}): Promise<{ session: Session; setCookies: string[] } | Response> {
    return this.#check(Context.of(request), need);
  }

  async #check(ctx: Context, need: RequireOptions): Promise<{ session: Session; setCookies: string[] } | Response> {
    const core = this.#core;
    if (core.settings.next) ctx.handed = ctx.headers.get(HANDED) ?? undefined;
    let session: Session | undefined;
    const refused = await core.answer(ctx, async () => {
      session = (await core.check(ctx, need)).session;
      return new Response();
    }, false);
    return session ? { session, setCookies: [...ctx.set.values()] } : refused;
  }

  /**
   * A handler of fetch's `Request` and `Response` for signed-in people: a Next.js route handler, or any server's. A
   * {@link SignInRefused} that `handler` throws is answered as the kit's own refusals are.
   */
  withSession<C = unknown>(
    handler: (request: Request, session: Session, context: C) => Response | Promise<Response>, need: RequireOptions = {},
  ): (request: Request, context: C) => Promise<Response> {
    return async (request, context) => {
      const ctx = Context.of(request);
      const got = await this.#check(ctx, need);
      return got instanceof Response ? got : this.#core.answer(ctx, async () => handler(request, got.session, context), false);
    };
  }

  // --- Express, Connect, node:http ---

  /** Middleware with the kit's routes: `app.use(signIn.express())`. Other requests go to `next`. */
  express(): NodeHandler {
    return (req, res, next) => {
      const { settings } = this.#core;
      const path = req.originalUrl ?? req.url ?? "/";
      if (!path.startsWith(`${settings.prefix}/`)) return next();
      const run = async (): Promise<boolean> => {
        const response = await this.handle(await toRequest(req, settings.appUrl, true));
        if (response) await sendResponse(res, response);
        return response !== undefined;
      };
      run().then((done) => done || next(), next);
    };
  }

  /** Middleware for a route of signed-in people: sets `req.matura`, or answers the refusal. */
  requireUser(need: RequireOptions = {}): NodeHandler {
    return (req, res, next) => {
      const run = async (): Promise<boolean> => {
        const got = await this.authenticate(await toRequest(req, this.#core.settings.appUrl, false), need);
        if (got instanceof Response) {
          await sendResponse(res, got);
          return false;
        }
        req.matura = got.session;
        addCookies(res, got.setCookies);
        return true;
      };
      run().then((go) => go && next(), next);
    };
  }

  // --- Next.js ---

  #next(): NextFunctions {
    const { next } = this.#options;
    if (!next) throw new Error("matura sign-in: give createSignIn the option next: { headers, redirect, NextResponse }");
    return next;
  }

  /** The kit's routes as `app/auth/[...matura]/route.ts`, for an app whose middleware does not run for them. */
  nextHandlers(): Record<"GET" | "POST", (request: Request) => Promise<Response>> {
    const run = async (request: Request) =>
      (await this.handle(request)) ?? Response.json({ error: "not_found" }, { status: 404, headers: { "matura-error": "not_found" } });
    return { GET: run, POST: run };
  }

  /**
   * The middleware (Next.js 16: the proxy). It answers the kit's routes, refuses requests for the paths in `protect` as
   * `requireUser` does, and refreshes the session for all others its matcher lets through.
   */
  nextMiddleware(options: { protect?: readonly Protect[] } = {}): (request: Request) => Promise<Response> {
    return async (request) => {
      const core = this.#core;
      const { NextResponse } = this.#next();
      const { appUrl } = core.settings;
      const own = await core.handle(request);
      if (own) return absolute(own, appUrl);
      const ctx = Context.of(request);
      const need = protection(options.protect ?? [], ctx.url.pathname);
      const headers = new Headers(request.headers);
      headers.set(PATH, core.here(ctx));
      const answer = await core.answer(ctx, async () => {
        let handed = "="; // the cookie is current
        try {
          const { refreshed } = need ? await core.check(ctx, need) : await core.current(ctx);
          if (refreshed && !core.settings.store) handed = await core.sealForRequest(refreshed);
        } catch (err) {
          if (need || !(err instanceof SignInRefused || err instanceof Unavailable)) throw err;
          if (err instanceof Unavailable) core.realm.log(err.message);
          handed = "-"; // a page for everybody: nobody is signed in on it
        }
        headers.set(HANDED, handed); // in place of what the client may have sent
        return NextResponse.next({ request: { headers } });
      }, false);
      return absolute(answer, appUrl);
    };
  }

  async #read(from: Headers | Request | undefined): Promise<Context> {
    // before the settings: at a build this is what tells Next.js that the page is made at each request
    const headers = from instanceof Headers ? from : (from?.headers ?? (await this.#next().headers()));
    const at = headers.get(PATH);
    const ctx = new Context("GET", new URL(this.#core.settings.appUrl + (returnToOk(at) ? at : this.#core.settings.afterSignIn)), headers);
    // whatever the middleware said or, when it did not run, the cookie as it is: nothing here can set a new one
    ctx.handed = headers.get(HANDED) ?? "=";
    return ctx;
  }

  /** In a server component or route handler of Next.js: the session, or null. It is only read here, never refreshed. */
  async session(from?: Headers | Request): Promise<Session | null> {
    try {
      const ctx = await this.#read(from);
      return (await this.#core.current(ctx)).session;
    } catch (err) {
      if (err instanceof SignInRefused && err.code === "signed_out") return null;
      throw err;
    }
  }

  /**
   * As {@link session}, and redirects to sign-in when there is none or when `stepUp` is not met. Throws
   * {@link SignInRefused} when the permission is missing. Use it in every page: a matcher can miss one.
   */
  async requireSession(need: Omit<RequireOptions, "bearer"> = {}, from?: Headers | Request): Promise<Session> {
    const ctx = await this.#read(from);
    const core = this.#core;
    try {
      const { session } = await core.current(ctx);
      core.demand(ctx, session.principal, need);
      return session;
    } catch (err) {
      if (!(err instanceof SignInRefused) || !err.detail.signIn) throw err;
      return this.#next().redirect(core.signInUrl({ ...err.detail.signIn, return_to: core.here(ctx) }));
    }
  }
}

/** The sign-in kit of an app. Throws when a setting is missing or unsafe (contract §13.1). */
export function createSignIn(options: SignInOptions): SignIn {
  return new SignIn(options);
}

/** With the settings of the environment (`MATURA_ISSUER`, …); `options` win. */
createSignIn.fromEnv = (options: Partial<SignInOptions> = {}, environment = env()): SignIn =>
  new SignIn({ ...optionsFromEnv(environment), ...options });
