// SPDX-License-Identifier: Apache-2.0
// Where an organisation's members land (docs/review/2026-11-30-portals-roles-linking.md §1.2): Matura's portal for
// it, or the organisation's own, and which addresses of the latter this portal is willing to send anyone to.
import type { MyTenant } from "../lib/types";

const LOCAL = new Set(["localhost", "127.0.0.1", "[::1]"]);

/**
 * The address as the browser reads it, when it may be followed: https, or http on this computer (localhost, 127.0.0.1,
 * [::1] and names ending in .localhost), without a user name. The server accepts no other when it is registered; this
 * is the portal's own guard.
 */
export function safePortalAddress(raw: string | null | undefined): string | undefined {
  if (!raw) return undefined;
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return undefined; // not an absolute address
  }
  const local = LOCAL.has(u.hostname) || u.hostname.endsWith(".localhost");
  if (u.username || u.password || !(u.protocol === "https:" || (u.protocol === "http:" && local))) return undefined;
  return u.href;
}

/** The organisation's own portal, when its members are sent there; undefined: they use Matura's. */
export function externalPortal(t: MyTenant): string | undefined {
  return t.portal?.mode === "external" ? safePortalAddress(t.portal.url) : undefined;
}

/** Goes to an organisation's own portal in place of this page, so that Back does not return here only to leave again. */
export function leaveFor(url: string): void {
  location.replace(url);
}
