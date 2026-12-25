// SPDX-License-Identifier: Apache-2.0
"use client";

// The routes of the sign-in kit in the app's backend (contract §13.2). No token comes here: the browser sends its
// cookie, which no script can read.

export interface User {
  id: string;
  /** "" when not known. */
  email: string;
  /** "" when not known. */
  name: string;
}

export interface CurrentOrganisation {
  id: string;
  slug: string;
}

export interface Organisation extends CurrentOrganisation {
  name: string;
  /** Whether the person can switch to it now. */
  selectable: boolean;
  /** Why not: `suspended`, `pending_deletion`, `app_not_enabled` or `inactive`. */
  reason: string | null;
  requires_mfa: boolean;
  current: boolean;
}

/** The answer of `GET /me`. */
export interface Me {
  user: User;
  organisation: CurrentOrganisation;
  organisation_roles: string[];
  roles: string[];
  permissions?: string[];
  permissions_ref?: true;
  step_up: boolean;
  portal_url: string | null;
  allowed?: Record<string, boolean>;
}

/** A refusal of the backend, or no answer from it. */
export class MaturaError extends Error {
  constructor(
    /** The kit's code, such as `not_a_member`; `unavailable` without an answer, `unexpected_answer` for one that is not the kit's. */
    readonly code: string,
    /** The HTTP status; 0 without an answer. */
    readonly status: number,
    /** Where signing in helps: the address to open. */
    readonly signInUrl: string | null = null,
  ) {
    super(`matura: ${code}`);
    this.name = "MaturaError";
  }
}

/** Ask the backend; `form` makes it a post. */
export async function ask<T>(url: string, form?: Record<string, string>): Promise<T> {
  let response: Response;
  try {
    response = await fetch(url, {
      ...(form ? { method: "POST", body: new URLSearchParams(form) } : {}),
      headers: { accept: "application/json" }, cache: "no-store", credentials: "same-origin",
    });
  } catch {
    throw new MaturaError("unavailable", 0);
  }
  const { status, ok } = response;
  const body = (await response.json().catch(() => null)) as (T & { error?: unknown; sign_in_url?: unknown }) | null;
  if (ok && body && typeof body === "object") return body;
  const code = typeof body?.error === "string" ? body.error : status > 501 ? "unavailable" : "unexpected_answer";
  throw new MaturaError(code, status, typeof body?.sign_in_url === "string" ? body.sign_in_url : null);
}

export function withQuery(url: string, query: Record<string, string | undefined>): string {
  const given = Object.entries(query).filter((e): e is [string, string] => e[1] !== undefined);
  const q = new URLSearchParams(given).toString();
  return q ? `${url}${url.includes("?") ? "&" : "?"}${q}` : url;
}
