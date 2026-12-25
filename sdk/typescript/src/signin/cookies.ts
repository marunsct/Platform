// SPDX-License-Identifier: Apache-2.0
/** The kit's cookies: names, attributes, and a session cut into parts (contract §13.3). */

export const PART = 3800;
const PARTS = 3;
/** Session cookies of more characters together are not read. */
const READ_AT_MOST = 12_000;

export interface CookieNames {
  readonly session: string;
  readonly signin: string;
  readonly retry: string;
  readonly secure: boolean;
}

/** `__Host-` names on https; names with the port on http, because all apps on one localhost share their cookies. */
export function cookieNames(origin: string): CookieNames {
  const url = new URL(origin);
  const [before, after] = url.protocol === "https:" ? ["__Host-", ""] : ["", `_${url.port || "80"}`];
  const name = (s: string) => `${before}${s}${after}`;
  return { session: name("matura"), signin: name("matura_signin"), retry: name("matura_retry"), secure: before !== "" };
}

const partNames = (session: string): string[] => Array.from({ length: PARTS }, (_, i) => `${session}.${i}`);

/** The cookies of a `Cookie` header; the first one of a name counts. */
export function parseCookies(header: string | null | undefined): Map<string, string> {
  const out = new Map<string, string>();
  for (const pair of (header ?? "").split(";")) {
    const i = pair.indexOf("=");
    const name = pair.slice(0, Math.max(i, 0)).trim();
    if (name && !out.has(name)) out.set(name, pair.slice(i + 1).trim());
  }
  return out;
}

/** Whether the request's session cookies are few enough characters to be read. */
export function readable(names: Pick<CookieNames, "session">, cookies: ReadonlyMap<string, string>): boolean {
  let n = 0;
  for (const name of [names.session, ...partNames(names.session)]) n += cookies.get(name)?.length ?? 0;
  return n <= READ_AT_MOST;
}

/** The session's value from the request's cookies. */
export function joinSession(session: string, cookies: ReadonlyMap<string, string>): string | undefined {
  const whole = cookies.get(session);
  if (whole !== undefined) return whole;
  let out: string | undefined;
  for (const name of partNames(session)) {
    const part = cookies.get(name);
    if (part === undefined) break;
    out = (out ?? "") + part;
  }
  return out;
}

/** The cookies that carry `value`; undefined when it is too long for them. */
export function splitSession(session: string, value: string): Map<string, string> | undefined {
  if (value.length <= PART) return new Map([[session, value]]);
  if (value.length > PART * PARTS) return undefined;
  const out = new Map<string, string>();
  partNames(session).forEach((name, i) => {
    const part = value.slice(i * PART, (i + 1) * PART);
    if (part) out.set(name, part);
  });
  return out;
}

/** The session cookies the request had and `kept` does not set again. */
export function clearedNames(
  names: Pick<CookieNames, "session">, cookies: ReadonlyMap<string, string>, kept?: ReadonlyMap<string, string>,
): string[] {
  return [names.session, ...partNames(names.session)].filter((n) => cookies.has(n) && !kept?.has(n));
}

/** A `Set-Cookie` value; `maxAge` 0 clears the cookie. */
export function setCookie(names: Pick<CookieNames, "secure">, name: string, value: string, maxAge: number): string {
  return `${name}=${value}; Path=/; Max-Age=${maxAge}; HttpOnly; SameSite=Lax${names.secure ? "; Secure" : ""}`;
}
