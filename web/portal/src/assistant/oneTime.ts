// SPDX-License-Identifier: Apache-2.0
// The values a confirmed change tells once (a client secret, an invitation link, a token). They go from the reply to
// the shown-once dialog and nowhere else.
import type { Once, OnceValue } from "../ui/OnceDialog";

// the fields api/openapi.yaml marks x-matura-secret in the answers of what the assistant may propose
const SECRET: Record<string, string> = {
  client_secret: "Client secret",
  accept_url: "Invitation link",
  temporary_password: "Temporary password",
  secret: "Signing secret",
  token: "SCIM token",
};
// shown beside them, to say what they belong to
const BESIDE: Record<string, string> = { client_id: "Client ID", email: "For", scim_base_url: "SCIM base URL" };

export function oneTimeValues(operation: string, title: string, body: unknown): Once | null {
  const secrets: OnceValue[] = [];
  const beside: OnceValue[] = [];
  const walk = (value: unknown, depth: number) => {
    if (!value || typeof value !== "object" || depth > 3) return;
    for (const [name, v] of Object.entries(value)) {
      // a sign-up link's address is the thing to pass on
      const label = SECRET[name] ?? (name === "url" && operation === "createSignupLink" ? "Sign-up link" : undefined);
      if (typeof v !== "string") walk(v, depth + 1);
      else if (v && label) secrets.push({ label, value: v });
      else if (v && BESIDE[name]) beside.push({ label: BESIDE[name], value: v });
    }
  };
  walk(body, 0);
  const last = secrets.pop();
  return last ? { ...last, title, also: [...beside, ...secrets] } : null;
}
