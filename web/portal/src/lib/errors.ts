// SPDX-License-Identifier: Apache-2.0
// What to tell the user when a request fails. The server's problem detail says why; it is shown unless the portal
// can say something more useful.
import { ApiError } from "./api";

/** The problem an operator's sign-in without a second factor is refused with; the portal offers to give one. */
export const SECOND_FACTOR = "operator-second-factor-required";

/** The server's detail for a plain "your role is too low" refusal. */
const NEED_ROLE = "you do not have permission to do this";

/** A 403 that only says the caller's role in the organisation is too low. */
export function needsAdmin(err: unknown): boolean {
  return err instanceof ApiError && err.forbidden && err.code === "forbidden" && (err.detail === NEED_ROLE || !err.detail);
}

export function sentence(s: string): string {
  const t = s.trim();
  if (!t) return "";
  return t[0]!.toUpperCase() + t.slice(1) + (/[.!?…]$/.test(t) ? "" : ".");
}

const forbidden: Record<string, { title: string; text: string }> = {
  "support-access-required": {
    title: "Support access needed",
    text: "Operators see this only with support access the organisation approved. Ask one of its owners to approve a support access request.",
  },
  "support-access-read-only": {
    title: "Support access is read-only",
    text: "Support access is read-only. An owner or admin of the organisation has to make this change.",
  },
  "tenant-suspended": {
    title: "Organisation suspended",
    text: "This organisation is suspended. Contact the installation's operators.",
  },
  [SECOND_FACTOR]: { title: "Second factor needed", text: "Operator access needs a sign-in with your second factor." },
  "operator-service-account": { title: "Not a person's sign-in", text: "A client's service account has no operator access here." },
  "operator-only": { title: "Operators only", text: "Only installation operators can do this." },
};

/** Heading and explanation for a 403 that is not about the caller's role. */
export function forbiddenMessage(err: ApiError): { title: string; text: string } {
  return forbidden[err.code] ?? { title: "Not allowed", text: sentence(err.detail) };
}

/**
 * A refusal to onboard someone without their consent: adding an existing account directly, or creating one with a
 * temporary password, is for operators and verified domains only (spec §5.1). Everyone else sends an invitation.
 */
export function needsInvitation(err: unknown): boolean {
  return err instanceof ApiError && err.forbidden && !needsAdmin(err) && !(err.code in forbidden) && !err.code.startsWith("tenant-");
}

function tooMany(seconds: number | undefined): string {
  if (!seconds) return "Too many requests. Wait a moment and try again.";
  return `Too many requests. Try again in ${seconds} second${seconds === 1 ? "" : "s"}.`;
}

export function errorText(err: unknown): string {
  if (err instanceof ApiError && err.status === 429) return tooMany(err.retryAfter);
  if (err instanceof ApiError && err.status === 409) {
    if (err.code === "idempotency-in-flight") {
      return "The same request is still running. Wait a moment, then check the list before trying again.";
    }
    if (/idempot|replay/.test(err.code)) {
      return "This request already ran, and its reply held a secret that cannot be shown again. If the list shows the result, replace it: rotate the secret, create a new token or resend the invitation.";
    }
  }
  if (needsAdmin(err)) return "You need admin access for this.";
  if (err instanceof ApiError && err.forbidden) return forbiddenMessage(err).text;
  if (err instanceof ApiError && err.code === "plan-limit") return sentence(err.detail);
  return err instanceof Error ? err.message : String(err);
}
