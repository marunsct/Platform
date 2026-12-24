// SPDX-License-Identifier: Apache-2.0
/**
 * HTTP helpers: authenticate a request, check permissions, receive webhooks. They depend on no framework;
 * {@link maturaMiddleware} fits Express and Connect, {@link withPrincipal} a Next.js route handler.
 */

import { AsyncLocalStorage } from "node:async_hooks";

import { InvalidEvent, type Contract, type Executor } from "./contract.js";
import type { Transaction } from "./feed.js";
import type { Principal } from "./principal.js";
import type { Revocations } from "./revocations.js";
import { BadSignature, requireSecret, verify as verifySignature } from "./signatures.js";
import type { TenantSync } from "./tenant-sync.js";
import { RoutingError, tenantProblem } from "./tenant.js";
import { InvalidToken, KeysUnavailable, PermissionsUnavailable, bearer, type Verifier } from "./tokens.js";

/** Request headers as Node (`IncomingMessage.headers`), Express, or fetch (`Headers`) give them. */
export type HeaderBag = Headers | Record<string, string | string[] | undefined>;

/** A header value by case-insensitive name (the first one when repeated). */
export function header(headers: HeaderBag, name: string): string | undefined {
  if (typeof (headers as Headers).get === "function") return (headers as Headers).get(name) ?? undefined;
  const want = name.toLowerCase();
  for (const [k, v] of Object.entries(headers as Record<string, string | string[] | undefined>)) {
    if (k.toLowerCase() === want) return Array.isArray(v) ? v[0] : v;
  }
  return undefined;
}

/** The caller has no permission for this action (answer 403). */
export class Forbidden extends Error {
  readonly status = 403;
  constructor(message: string) {
    super(message);
    this.name = "Forbidden";
  }
}

/**
 * The token carries `perms_ref`, and nothing told the SDK which permissions that means (answer 500: it is the app's
 * configuration, not the caller, that lacks something).
 */
export class PermissionsNotExpanded extends Error {
  readonly status = 500;
  constructor() {
    super("this token carries perms_ref: configure RolePermissions");
    this.name = "PermissionsNotExpanded";
  }
}

/**
 * Verify the request's `Authorization: Bearer …` token. Throws `InvalidToken` (401), or `KeysUnavailable` (503, with
 * `retryAfterSeconds`) when no signing key could be loaded.
 */
export function authenticate(verifier: Verifier, headers: HeaderBag): Promise<Principal> {
  return Promise.resolve().then(() => verifier.verify(bearer(header(headers, "authorization"))));
}

/**
 * Throw {@link Forbidden} unless the principal has every permission (`*` grants all), or {@link PermissionsNotExpanded}
 * while its `permsRef` is set.
 */
export function requirePermission(principal: Principal, ...permissions: string[]): Principal {
  if (principal.permsRef && permissions.length) throw new PermissionsNotExpanded();
  const missing = permissions.filter((p) => !principal.has(p));
  if (missing.length) {
    throw new Forbidden(`you need the permission ${missing.join(", ")}; ask a tenant admin for a role that includes it`);
  }
  return principal;
}

/** Throw {@link Forbidden} unless the token is for a tenant. */
export function requireTenant(principal: Principal): Principal {
  if (!principal.tenantId) throw new Forbidden("choose an organisation first");
  return principal;
}

const requests = new AsyncLocalStorage<Principal>();

/** The principal of the request being served (behind {@link maturaMiddleware} or {@link withPrincipal}). */
export function currentPrincipal(): Principal | undefined {
  return requests.getStore();
}

/** Run `fn` with `principal` as the {@link currentPrincipal}: for a framework of your own, a job or a test. */
export function runWithPrincipal<T>(principal: Principal, fn: () => T): T {
  return requests.run(principal, fn);
}

/** What a route asks of its caller. */
export interface RequireOptions {
  /** Permissions the caller needs, all of them (`*` grants all). */
  permissions?: string[];
  /** The token must be for a tenant. */
  tenant?: boolean;
  /** Runs once the token is verified, for example to write the just-in-time contract rows. A rejection fails the request. */
  onPrincipal?: (principal: Principal) => unknown;
}

export interface ErrorAnswer {
  status: number;
  headers: Record<string, string>;
  /** problem+json. */
  body: string;
}

/**
 * The answer for a request refused with `InvalidToken` (401), `Forbidden` (403), a tenant that cannot be served
 * (`TenantNotReady` 503, `TenantSuspended` and `NoTenant` 403), `KeysUnavailable` or `PermissionsUnavailable` (503), or
 * `PermissionsNotExpanded` (500); null for any other error.
 */
export function errorAnswer(err: unknown): ErrorAnswer | null {
  const answer = (status: number, detail: string, headers: Record<string, string> = {}): ErrorAnswer => ({
    status, headers: { "content-type": "application/problem+json", ...headers },
    body: JSON.stringify({ status, detail }),
  });
  if (err instanceof InvalidToken) return answer(401, err.message, { "www-authenticate": 'Bearer realm="matura"' });
  // the detail does not say why: that names the endpoint and the network error
  if (err instanceof KeysUnavailable) {
    return answer(503, "sign-in cannot be checked at the moment; try again", { "retry-after": String(Math.ceil(err.retryAfterSeconds)) });
  }
  if (err instanceof PermissionsUnavailable) {
    return answer(503, "your permissions cannot be read at the moment; try again", { "retry-after": String(err.retryAfterSeconds) });
  }
  if (err instanceof PermissionsNotExpanded) return answer(500, err.message);
  if (err instanceof Forbidden) return answer(403, err.message);
  return tenantProblem(err);
}

async function admit(verifier: Verifier, headers: HeaderBag, options: RequireOptions): Promise<Principal> {
  const principal = await authenticate(verifier, headers);
  if (options.tenant) requireTenant(principal);
  requirePermission(principal, ...(options.permissions ?? []));
  await options.onPrincipal?.(principal);
  return principal;
}

/** The part of an Express or Connect request the middleware uses; it sets `principal`. */
export interface MiddlewareRequest {
  headers: HeaderBag;
  principal?: Principal;
}

/** The part of a `node:http` response (so Express's and Connect's) the middleware uses. */
export interface MiddlewareResponse {
  statusCode: number;
  setHeader(name: string, value: string): unknown;
  end(body: string): unknown;
}

/**
 * Express and Connect middleware: verifies the bearer token, sets `req.principal`, and runs the rest of the request
 * with it as the {@link currentPrincipal}. A refused request is answered as {@link errorAnswer} says; other errors go
 * to `next`. Body parsers that read the request as a stream belong before it, or the context is lost.
 *
 * ```ts
 * app.use("/api", maturaMiddleware(verifier));
 * app.post("/api/notes", maturaMiddleware(verifier, { permissions: ["note.write"] }), addNote);
 * ```
 */
export function maturaMiddleware(verifier: Verifier, options: RequireOptions = {}): (
  req: MiddlewareRequest,
  res: MiddlewareResponse,
  next: (err?: unknown) => void,
) => void {
  const refuse = (err: unknown, res: MiddlewareResponse, next: (err?: unknown) => void): void => {
    const answer = errorAnswer(err);
    if (!answer) return next(err);
    res.statusCode = answer.status;
    for (const [name, value] of Object.entries(answer.headers)) res.setHeader(name, value);
    res.end(answer.body);
  };
  return (req, res, next) => {
    admit(verifier, req.headers, options).then(
      (principal) => {
        req.principal = principal;
        requests.run(principal, () => {
          try {
            next();
          } catch (err) {
            refuse(err, res, next);
          }
        });
      },
      (err) => refuse(err, res, next),
    );
  };
}

/**
 * A Next.js route handler (or any handler of fetch's `Request` and `Response`) for signed-in callers: verifies the
 * bearer token, then calls `handler` with the principal, which is also the {@link currentPrincipal} meanwhile. A refused
 * request, also one `handler` refuses by throwing `Forbidden` or a tenant error, is answered as {@link errorAnswer}
 * says.
 *
 * ```ts
 * export const POST = withPrincipal(verifier, async (request, principal) => Response.json(await add(principal)),
 *   { permissions: ["note.write"] });
 * ```
 */
export function withPrincipal<C = unknown>(
  verifier: Verifier,
  handler: (request: Request, principal: Principal, context: C) => Response | Promise<Response>,
  options: RequireOptions = {},
): (request: Request, context: C) => Promise<Response> {
  return async (request, context) => {
    try {
      const principal = await admit(verifier, request.headers, options);
      return await requests.run(principal, async () => handler(request, principal, context));
    } catch (err) {
      const answer = errorAnswer(err);
      if (!answer) throw err;
      return new Response(answer.body, { status: answer.status, headers: answer.headers });
    }
  };
}

export interface WebhookResponse {
  status: number;
  /** Empty for 204; otherwise JSON `{"detail": "…"}`. */
  body: string;
}

export interface WebhookHandlerOptions {
  /**
   * The endpoint's signing secret (`whsec_…`). After an operator rotates it (`:rotate-secret`) Matura signs with the
   * new and the replaced secret until the overlap ends, so either one is accepted; give the new one before then. Give
   * two also while an endpoint is being replaced by another, which gets a secret of its own.
   */
  secret: string | Uint8Array | (string | Uint8Array)[];
  /**
   * Largest body accepted, in bytes (default 1 MiB): a larger one is answered 413 before its signature is computed.
   * The framework has read the body by then, so set its own body limit on this route too.
   */
  maxBytes?: number;
  /** Required unless `tenants` is given. */
  contract?: Contract;
  /**
   * Contract tables in every tenant's storage: each event goes to its tenant's storage (`TenantSync.apply`) instead of
   * `contract`, `transaction` and `db`. A storage that cannot be written is still answered 204; `tenants.catchUp()`
   * brings it up to date.
   */
  tenants?: TenantSync;
  /** Runs each event in one transaction (recommended). */
  transaction?: Transaction;
  /** Or an executor used as is (the caller handles transactions, e.g. autocommit SQLite in tests). */
  db?: Executor;
  /** Signature tolerance in seconds (default 300). */
  toleranceSeconds?: number;
  /** Current time in Unix seconds, for tests. */
  now?: () => number;
  /** Gets each `matura.revocation.created` event, so the Verifier using it refuses revoked tokens at once. */
  revocations?: Revocations;
}

function problem(status: number, detail: string): WebhookResponse {
  return { status, body: JSON.stringify({ detail }) };
}

/**
 * `POST /matura/events`: verify the signature, parse the CloudEvent and apply it (contract §10.2).
 * Answers 204 (applied, or already applied), 401 (bad signature), 400 (not a Matura event) or 413 (larger than
 * `maxBytes`).
 * Database errors are thrown, so the framework answers 5xx and Matura retries. An empty secret, or none, throws here.
 */
export function webhookHandler(opts: WebhookHandlerOptions): (
  rawBody: string | Uint8Array,
  headers: HeaderBag,
) => Promise<WebhookResponse> {
  const run: Transaction | undefined = opts.transaction ?? (opts.db ? (fn) => fn(opts.db as Executor) : undefined);
  const { tenants, contract } = opts;
  if (!tenants && (!run || !contract)) {
    throw new Error("webhookHandler needs tenants, or a contract with a transaction or a db");
  }
  const secrets = Array.isArray(opts.secret) ? opts.secret : [opts.secret];
  if (!secrets.length) throw new Error("webhookHandler needs a signing secret");
  secrets.forEach(requireSecret);
  const maxBytes = opts.maxBytes !== undefined && opts.maxBytes > 0 ? opts.maxBytes : 1 << 20;
  return async (rawBody, headers) => {
    const size = typeof rawBody === "string" ? Buffer.byteLength(rawBody, "utf8") : rawBody.byteLength;
    if (size > maxBytes) return problem(413, "the event is too large");
    const sig = header(headers, "matura-signature");
    let lastError: BadSignature | undefined;
    let ok = false;
    for (const s of secrets) {
      try {
        const now = opts.now?.();
        verifySignature(s, rawBody, sig, {
          ...(now !== undefined ? { now } : {}),
          ...(opts.toleranceSeconds !== undefined ? { toleranceSeconds: opts.toleranceSeconds } : {}),
        });
        ok = true;
        break;
      } catch (err) {
        if (!(err instanceof BadSignature)) throw err;
        lastError = err;
      }
    }
    if (!ok) return problem(401, lastError?.message ?? "signature does not match");
    let event: unknown;
    try {
      event = JSON.parse(typeof rawBody === "string" ? rawBody : Buffer.from(rawBody).toString("utf8"));
    } catch {
      return problem(400, "body is not JSON");
    }
    if (!event || typeof event !== "object" || Array.isArray(event)) return problem(400, "body is not a CloudEvent");
    opts.revocations?.apply(event as Record<string, unknown>);
    try {
      if (tenants) await tenants.apply(event as Record<string, unknown>);
      else await run!((db) => contract!.apply(db, event as Record<string, unknown>));
    } catch (err) {
      if (err instanceof InvalidEvent || (tenants && err instanceof RoutingError)) return problem(400, err.message);
      throw err;
    }
    return { status: 204, body: "" };
  };
}
