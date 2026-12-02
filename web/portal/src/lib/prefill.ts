// SPDX-License-Identifier: Apache-2.0
// What a page takes from a link into its form (docs/review/2026-11-30-assistant-ux.md 4.7): the invitation dialog, the
// sign-up link dialog and the single sign-on form. Only the names listed here are ever read, none of them a secret; a
// value that does not pass its check is left out. Nothing is sent until the person submits the form.

export type PrefillKind = "invite" | "signup" | "sso";

interface Param {
  /** What the assistant's panel calls it. */
  label: string;
  /** Other names the same value may arrive under. */
  also?: string[];
  read: (value: string) => string | undefined;
}

const text =
  (max: number) =>
  (v: string): string | undefined => {
    const t = v.trim();
    return t && t.length <= max ? t : undefined;
  };
const oneOf =
  (...allowed: string[]) =>
  (v: string) =>
    allowed.find((a) => a === v.trim().toLowerCase());
// never owner: that is chosen by hand
const ROLE = oneOf("member", "admin", "billing");
const DAYS: Record<string, string> = { "86400": "1d", "604800": "7d", "2592000": "30d" };

export const PREFILL: Record<PrefillKind, Record<string, Param>> = {
  invite: {
    email: { label: "Email", read: text(254) },
    tenant_role: { label: "Organisation role", also: ["role"], read: ROLE },
  },
  signup: {
    label: { label: "Label", read: text(100) },
    max_uses: { label: "How many people", read: (v) => (/^[1-9]\d{0,5}$/.test(v.trim()) ? v.trim() : undefined) },
    domains: { label: "Domains", also: ["allowed_email_domains", "domain"], read: text(500) },
    expiry: { label: "Expires", also: ["expires_in"], read: (v) => DAYS[v.trim()] ?? oneOf("1d", "7d", "30d")(v) },
  },
  sso: {
    protocol: { label: "Protocol", read: oneOf("oidc", "saml") },
    display_name: { label: "Name", also: ["name"], read: text(100) },
    discovery_url: { label: "Issuer URL", also: ["issuer_url", "issuer"], read: text(500) },
    client_id: { label: "Client ID", read: text(300) },
    metadata_url: { label: "Metadata URL", read: text(500) },
    default_tenant_role: { label: "Role for people who join", read: ROLE },
  },
};

/**
 * The values a form takes from source, by their names here; labels are theirs, in the same order, and taken the names
 * in source they came from.
 */
export function prefill(kind: PrefillKind, source: object) {
  const values: Record<string, string> = {};
  const labels: string[] = [];
  const taken: string[] = [];
  const from = source as Record<string, unknown>;
  for (const [name, p] of Object.entries(PREFILL[kind])) {
    for (const key of [name, ...(p.also ?? [])]) {
      const raw = from[key];
      const value = typeof raw === "string" || typeof raw === "number" ? p.read(String(raw)) : undefined;
      if (value === undefined) continue;
      values[name] = value;
      labels.push(p.label);
      taken.push(key);
      break;
    }
  }
  return { values, labels, taken };
}

/** Changes to a page's address that take every value of this kind out of it again. */
export const cleared = (kind: PrefillKind): Record<string, undefined> => Object.fromEntries(Object.keys(PREFILL[kind]).map((k) => [k, undefined]));
