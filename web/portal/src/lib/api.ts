// SPDX-License-Identifier: Apache-2.0
// HTTP client for maturad's API on the same origin. Errors come back as problem+json (RFC 9457) and surface as
// ApiError; a 401 starts signing in again (once: see Auth.reauthenticate), unless the server asks for a newer or
// stronger sign-in for one action, which the page that asked does; every POST carries an Idempotency-Key so a retry
// never runs twice.
import type { Auth } from "./auth";
import { t } from "../i18n";

/** Starts the type of every problem document maturad answers. */
export const PROBLEM_TYPE_PREFIX = "urn:matura:problem:";

/** The problem type of a 401 for a session that is good but too old, or too weak, for the action (RFC 9470). */
const STEP_UP = "insufficient-user-authentication";

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly type: string,
    readonly detail: string,
    /** Seconds to wait, from Retry-After. */
    readonly retryAfter?: number,
    /** The organisations a "last-owner" refusal names. */
    readonly tenants?: string[],
    /** The setting an "invalid-configuration" refusal names. */
    readonly field?: string,
    /** What an "insufficient-user-authentication" refusal asks the next sign-in for. */
    readonly signIn?: { maxAge?: number; acrValues?: string },
    /** What a refusal says about each field of a form, by name. */
    readonly fields?: Record<string, string>,
  ) {
    super(detail || `request failed (${status})`);
    this.name = "ApiError";
  }

  /**
   * The name in the problem type, e.g. "forbidden", "last-owner", "conflict": what follows `urn:matura:problem:`, or the
   * last path segment of the earlier form (https://matura.dev/problems/<name>).
   */
  get code(): string {
    if (this.type.startsWith(PROBLEM_TYPE_PREFIX)) return this.type.slice(PROBLEM_TYPE_PREFIX.length);
    return this.type.split("/").pop() ?? "";
  }

  get forbidden(): boolean {
    return this.status === 403;
  }

  get notFound(): boolean {
    return this.status === 404;
  }
}

export interface RequestOptions {
  body?: unknown;
  csv?: string; // sent as it is, in place of a JSON body
  version?: number; // sent as If-Match for optimistic concurrency
  file?: boolean; // the reply is a file: resolve to its Blob
  stream?: boolean; // the reply is read as it arrives: resolve to the Response; no Idempotency-Key
  signal?: AbortSignal;
}

export interface ApiClient {
  request<T>(method: string, path: string, opts?: RequestOptions): Promise<T>;
  get<T>(path: string, signal?: AbortSignal): Promise<T>;
  post<T>(path: string, body?: unknown): Promise<T>;
  put<T>(path: string, body?: unknown): Promise<T>;
  patch<T>(path: string, body: unknown, version?: number): Promise<T>;
  del(path: string): Promise<void>;
  /** A file the server sends. A reply cut off part-way is an error, never a shorter file. */
  download(path: string): Promise<Blob>;
}

export interface ApiClientOptions {
  auth: Pick<Auth, "headers" | "reauthenticate">;
  fetch?: typeof fetch;
  baseUrl?: string;
  idempotencyKey?: () => string;
}

export function createApiClient(o: ApiClientOptions): ApiClient {
  const doFetch = o.fetch ?? ((...a: Parameters<typeof fetch>) => fetch(...a));
  const base = o.baseUrl ?? "";
  const newKey = o.idempotencyKey ?? (() => crypto.randomUUID());

  async function request<T>(method: string, path: string, opts: RequestOptions = {}): Promise<T> {
    const headers: Record<string, string> = { Accept: "application/json", ...(await o.auth.headers()) };
    let body: string | undefined;
    if (opts.body !== undefined) {
      headers["Content-Type"] = "application/json";
      body = JSON.stringify(opts.body);
    }
    if (opts.csv) {
      headers["Content-Type"] = "text/csv";
      body = opts.csv;
    }
    if (method === "POST" && !opts.stream) headers["Idempotency-Key"] = newKey();
    if (opts.version !== undefined) headers["If-Match"] = `"${opts.version}"`;

    let res: Response;
    try {
      res = await doFetch(base + path, { method, headers, body, signal: opts.signal });
    } catch (err) {
      if ((err as Error).name === "AbortError") throw err;
      throw new ApiError(0, "network", t("Could not reach the server. Check your connection and try again."));
    }
    if (res.status === 401) {
      const refused = await toError(res);
      if (refused.code === STEP_UP) throw refused; // signing in again here would only meet the same refusal
      if (o.auth.reauthenticate()) throw new ApiError(401, "unauthenticated", t("Your session ended. Signing you in again…"));
      const { detail } = refused;
      throw new ApiError(
        401,
        "session-rejected",
        t("The server still refuses your sign-in after signing in again ({detail}). Sign out and try again, or ask your administrator.", { detail }),
      );
    }
    if (!res.ok) throw await toError(res);
    if (opts.stream) return res as T;
    if (res.status === 204) return undefined as T;
    if (opts.file) {
      try {
        return (await res.blob()) as T;
      } catch {
        throw new ApiError(0, "network", t("The download was cut off. Try again."));
      }
    }
    const text = await res.text();
    return (text ? JSON.parse(text) : undefined) as T;
  }

  return {
    request,
    get: (path, signal) => request("GET", path, { signal }),
    post: (path, body) => request("POST", path, { body }),
    put: (path, body) => request("PUT", path, { body }),
    patch: (path, body, version) => request("PATCH", path, { body, version }),
    del: (path) => request<void>("DELETE", path),
    download: (path) => request<Blob>("GET", path, { file: true }),
  };
}

async function toError(res: Response): Promise<ApiError> {
  let type = "about:blank";
  let detail = "";
  let tenants: string[] | undefined;
  let field: string | undefined;
  let signIn: ApiError["signIn"];
  let fields: Record<string, string> | undefined;
  try {
    const p = (await res.json()) as { type?: string; detail?: string; title?: string; tenants?: string[]; field?: string; max_age?: number; acr_values?: string; fields?: Record<string, string> };
    fields = p.fields;
    type = p.type ?? type;
    detail = p.detail ?? p.title ?? "";
    tenants = p.tenants;
    field = p.field;
    if (p.max_age !== undefined || p.acr_values !== undefined) signIn = { maxAge: p.max_age, acrValues: p.acr_values };
  } catch {
    // not problem+json: keep the status
  }
  const retryAfter = parseRetryAfter(res.headers.get("Retry-After"));
  return new ApiError(res.status, type, detail || res.statusText || `request failed (${res.status})`, retryAfter, tenants, field, signIn, fields);
}

/** Retry-After in seconds: a number of seconds or an HTTP date. */
export function parseRetryAfter(v: string | null, now = Date.now()): number | undefined {
  if (!v) return undefined;
  if (/^\s*\d+\s*$/.test(v)) return Number(v);
  const at = Date.parse(v);
  return Number.isNaN(at) ? undefined : Math.max(0, Math.ceil((at - now) / 1000));
}
