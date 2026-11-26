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
  /** These three are given to operators only. */
  instance_id?: string | null;
  error?: string | null;
  drift?: string | null;
}

export const bindingKeys = {
  tenant: (tid: string) => ["tenant", tid, "bindings"] as const,
};

export const bindingsPath = (tid: string) => `/v1/tenants/${encodeURIComponent(tid)}/bindings`;

export const bindingTone = (state: string): Tone => (state === "ready" ? "success" : state === "failed" ? "danger" : "neutral");

/** Where the binding's data is, as far as the answer says; the label of platform storage repeats one of the names. */
export const bindingPlace = (b: Binding) => [...new Set([b.location_label, b.database_name, b.schema_name, b.key_prefix].filter(Boolean))].join(" / ") || "—";
