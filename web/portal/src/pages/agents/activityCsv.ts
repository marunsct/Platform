// SPDX-License-Identifier: Apache-2.0
// The rows of an agent's activity as a CSV file for a spreadsheet.
import { reported, sentence } from "../../app/auditSentences";
import type { AuditEvent, AuditNames } from "../../lib/types";

/** The most rows a file holds. */
export const CSV_ROWS = 1000;

const data = (e: AuditEvent) => (e.data && typeof e.data === "object" ? e.data : {}) as Record<string, unknown>;

/** Whether the event is a refusal: Matura's own, or what an app says it refused. */
const refused = (e: AuditEvent) => e.action === "authz.denied" || e.action === "agent.token_refused" || (inApp(e) && data(e).outcome === "refused");
export const inApp = (e: AuditEvent) => e.action.startsWith("app.event.");

/**
 * A quoted cell. Names, summaries and what a client asked for are other people's text: one that a spreadsheet would read
 * as a formula gets an apostrophe in front.
 */
const cell = (v: string) => `"${(/^\s*[=+\-@\uff1d\uff0b\uff0d\uff20]|^[\t\r\n]/.test(v) ? `'${v}` : v).replace(/"/g, '""')}"`;

export function activityCsv(events: AuditEvent[], names: AuditNames): string {
  const rows = events.slice(0, CSV_ROWS).map((e) => {
    const person = e.actor.on_behalf_of ?? "";
    const slug = data(e).app;
    const app = reported(e, names)?.app ?? (typeof slug === "string" ? (names.apps?.[slug] ?? slug) : "");
    return [e.time, sentence(e, names), e.action, names.users?.[person] ?? person, app, refused(e) ? "refused" : inApp(e) ? "ok" : "", e.request_id ?? ""];
  });
  // the byte order mark says UTF-8 to Excel
  return "\ufeff" + [["Time", "What happened", "Action", "For", "App", "Outcome", "Request"], ...rows].map((r) => r.map(cell).join(",") + "\r\n").join("");
}
