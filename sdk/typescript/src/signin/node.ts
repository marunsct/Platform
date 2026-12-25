// SPDX-License-Identifier: Apache-2.0
/** Express, Connect and plain `node:http`: requests and answers of theirs to fetch's and back. */

import type { Session } from "./session.js";

/** The part of an Express, Connect or `node:http` request the kit uses. */
export interface NodeRequest {
  method?: string;
  url?: string;
  /** Express: the address before a router took its part off. */
  originalUrl?: string;
  headers: Record<string, string | string[] | undefined>;
  /** A body that a parser has read already. */
  body?: unknown;
  /** Set by `requireUser`. */
  matura?: Session;
}

/** The part of an Express, Connect or `node:http` response the kit uses. */
export interface NodeResponse {
  statusCode: number;
  setHeader(name: string, value: string | string[]): unknown;
  getHeader(name: string): unknown;
  writeHead(status: number, ...rest: unknown[]): unknown;
  end(body?: Uint8Array): unknown;
}

export type NodeHandler = (req: NodeRequest, res: NodeResponse, next: (err?: unknown) => void) => void;

declare global {
  // eslint-disable-next-line @typescript-eslint/no-namespace
  namespace Express {
    interface Request {
      /** The session of a route behind the sign-in kit's `requireUser`. */
      matura?: Session;
    }
  }
}

const MAX_BODY = 64 * 1024;

async function bodyOf(req: NodeRequest): Promise<{ body: string | Uint8Array<ArrayBuffer>; type?: string }> {
  const { body } = req;
  if (typeof body === "string") return { body };
  if (body instanceof Uint8Array) return { body: new Uint8Array(body) };
  if (body && typeof body === "object" && Object.keys(body).length) { // read by express.urlencoded or express.json
    const fields = Object.entries(body).filter((e): e is [string, string] => typeof e[1] === "string");
    return { body: new URLSearchParams(fields).toString(), type: "application/x-www-form-urlencoded" };
  }
  const chunks: Uint8Array<ArrayBuffer>[] = [];
  let size = 0;
  const stream = req as unknown as AsyncIterable<Uint8Array<ArrayBuffer>> & { readableEnded?: boolean };
  if (typeof stream[Symbol.asyncIterator] !== "function" || stream.readableEnded) return { body: "" };
  for await (const chunk of stream) {
    size += chunk.byteLength;
    if (size <= MAX_BODY) chunks.push(chunk);
  }
  if (size > MAX_BODY) return { body: "" }; // none of the kit's forms is that long
  return { body: new Uint8Array(await new Blob(chunks).arrayBuffer()) };
}

/** `req` as fetch's `Request`, with its body when `withBody`. */
export async function toRequest(req: NodeRequest, origin: string, withBody: boolean): Promise<Request> {
  const headers = new Headers();
  for (const [name, value] of Object.entries(req.headers)) {
    if (value === undefined || name.startsWith(":")) continue;
    for (const v of Array.isArray(value) ? value : [value]) headers.append(name, v);
  }
  const path = req.originalUrl ?? req.url ?? "/";
  const method = req.method ?? "GET";
  const init: RequestInit = { method, headers };
  if (withBody && method === "POST") {
    const { body, type } = await bodyOf(req);
    init.body = body;
    if (type) headers.set("content-type", type);
  }
  return new Request(origin + (path.startsWith("/") ? path : "/"), init);
}

export async function sendResponse(res: NodeResponse, response: Response): Promise<void> {
  res.statusCode = response.status;
  for (const [name, value] of response.headers) if (name !== "set-cookie") res.setHeader(name, value);
  const cookies = response.headers.getSetCookie();
  if (cookies.length) res.setHeader("Set-Cookie", cookies);
  res.end(new Uint8Array(await response.arrayBuffer()));
}

/**
 * Have the app's own answer set the kit's cookies. They are added when its headers are written, so that nothing the
 * handler sets in between replaces them or lets the answer be stored by a cache.
 */
export function addCookies(res: NodeResponse, cookies: readonly string[]): void {
  if (!cookies.length) return;
  const writeHead = res.writeHead;
  res.writeHead = function (status: number, ...rest: unknown[]) {
    res.writeHead = writeHead;
    const reason = typeof rest[0] === "string" ? [rest.shift()] : [];
    const given = rest[0];
    if (Array.isArray(given)) {
      const pairs = Array.isArray(given[0]) ? (given as [string, string][])
        : given.flatMap((v, i) => (i % 2 ? [] : [[String(v), given[i + 1]] as [string, string]]));
      for (const [name, value] of pairs) res.setHeader(name, value);
    } else if (given && typeof given === "object") {
      for (const [name, value] of Object.entries(given)) if (value !== undefined) res.setHeader(name, value as string);
    }
    const own = res.getHeader("Set-Cookie");
    res.setHeader("Set-Cookie", [...(Array.isArray(own) ? own : own === undefined ? [] : [String(own)]), ...cookies]);
    res.setHeader("Cache-Control", "no-store");
    return writeHead.call(res, status, ...reason);
  };
}
