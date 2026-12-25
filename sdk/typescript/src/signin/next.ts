// SPDX-License-Identifier: Apache-2.0
/** Next.js (App Router): the middleware keeps the session current, pages and route handlers read it. */

import type { RequireOptions } from "./kit.js";

/** The path the middleware saw, so that a page can send a person to sign-in and back. */
export const PATH = "x-matura-path";

/** A path the middleware protects, with what it asks: `"/notes/:path*"`, or `{ path: "/admin", permission: "…" }`. */
export type Protect = string | ({ path: string } & RequireOptions);

/** Whether `path` is one of `pattern`: `:name` stands for one segment, `:name*` at the end for any number of them. */
export function matches(pattern: string, path: string): boolean {
  const want = pattern.split("/").filter(Boolean);
  const have = path.split("/").filter(Boolean);
  const open = want.at(-1);
  if (open && /^:\w+\*$/.test(open)) {
    want.pop();
    if (have.length < want.length) return false;
    have.length = want.length;
  }
  return want.length === have.length && want.every((w, i) => /^:\w+$/.test(w) || w === have[i]);
}

/** What protects a path: the first pattern that fits it as it is written, or as Next.js reads it (decoded). */
export function protection(protect: readonly Protect[], path: string): RequireOptions | undefined {
  let decoded = path;
  try {
    decoded = decodeURIComponent(path);
  } catch {
    // no path of a page
  }
  for (const p of protect) {
    const { path: pattern, ...need } = typeof p === "string" ? { path: p } : p;
    if (matches(pattern, path) || matches(pattern, decoded)) return need;
  }
  return undefined;
}

/** `response` with an absolute address to go to: Next.js takes no other from its middleware. */
export function absolute(response: Response, origin: string): Response {
  const to = response.headers.get("location");
  if (to?.startsWith("/")) response.headers.set("location", origin + to);
  return response;
}
