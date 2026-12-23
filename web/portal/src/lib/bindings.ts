// SPDX-License-Identifier: Apache-2.0
// What Matura made for a tenant: one binding per app and service (technical specification §7.9).
import type { Tone } from "../ui/Badge";

export interface Binding {
  id: string;
  tenant_id: string;
  app_id: string;
  service: string;
  kind: string;
  mode: string;
  manager: string;
  state: string;
  location_label: string | null;
  database_name: string | null;
  schema_name: string | null;
  /** Valkey: what the tenant's keys and channels start with. */
  key_prefix?: string;
  dedicated?: boolean;
  /** Who must act for the binding to move on, what it waits for and since when; absent when it waits for nobody. */
  waiting_for?: "app" | "operator" | "matura";
  waiting?: string;
  waiting_since?: string;
  /** The latest count of the organisation's rows in the app's own database (ADR 0012), where Matura makes one. */
  data_check?: DataCheck;
  /** These three are given to operators only. */
  instance_id?: string | null;
  error?: string | null;
  drift?: string | null;
}

/** The latest plan, check or operator's vouch of a binding. */
export interface DataCheck {
  run_id: string;
  kind: "plan" | "check" | "vouch";
  /** counted, verified, rows_remain, incomplete, unproven, failed or vouched. */
  result: string;
  runner: string;
  finished_at: string | null;
  counted: number;
  kept: number;
  remaining: number;
  tables_with_rows: number;
  /** An operator confirmed the deletion while rows were still counted. */
  overridden?: boolean;
}

/** What Matura's latest count says, in a sentence for a person (no host, no error text: there is none to show). */
export function checkSentence(c: DataCheck): string {
  const rows = (n: number) => `${n} row${n === 1 ? "" : "s"}`;
  const tables = (n: number) => `${n} table${n === 1 ? "" : "s"}`;
  if (c.kind === "vouch") return c.overridden ? `An operator confirmed the deletion while ${rows(c.remaining)} in ${tables(c.tables_with_rows)} were still counted.` : "An operator confirmed the deletion; Matura did not count.";
  switch (c.result) {
    case "verified":
      return "Counted: nothing is left.";
    case "counted":
      return `Counted before the deletion: ${rows(c.counted)}.`;
    case "rows_remain":
      return `${rows(c.remaining)} remain in ${tables(c.tables_with_rows)}.`;
    case "incomplete":
      return "Counted nothing, but the app's data map does not cover every table, so this proves nothing.";
    case "unproven":
      return "Counted nothing, but the check login has never been seen to read a row, so this proves nothing.";
    case "failed":
      return "The count could not be made.";
  }
  return c.result;
}

/** Who must act, in words: "the app", "an operator" or "Matura". */
export const waitingWho = (b: Binding) => (b.waiting_for === "app" ? "the app" : b.waiting_for === "operator" ? "an operator" : b.waiting_for === "matura" ? "Matura" : "");

export const bindingKeys = {
  tenant: (tid: string) => ["tenant", tid, "bindings"] as const,
};

export const bindingsPath = (tid: string) => `/v1/tenants/${encodeURIComponent(tid)}/bindings`;

export const bindingTone = (state: string): Tone => (state === "ready" ? "success" : state === "failed" ? "danger" : "neutral");

/** Where the binding's data is, as far as the answer says; the label of platform storage repeats one of the names. */
export const bindingPlace = (b: Binding) => [...new Set([b.location_label, b.database_name, b.schema_name, b.key_prefix].filter(Boolean))].join(" / ") || "—";
