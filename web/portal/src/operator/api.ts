// SPDX-License-Identifier: Apache-2.0
// The operator area's API calls (/admin/v1 and the tenant routes operators have operator scope on). They live here,
// not in lib/endpoints.ts, so that they load with the area.
import { useMemo } from "react";
import { useApp } from "../app/context";
import type { ApiClient } from "../lib/api";
import type { Tenant } from "../lib/types";

export interface Stats {
  tenants: Record<string, number>; // by status, plus "total"
  users: Record<string, number>;
  apps: { total: number; items: { app: string; status: string; tenants: number }[] };
}

export interface TenantSummary extends Tenant {
  member_count: number;
}

export interface TenantList {
  items: TenantSummary[];
  next_cursor?: string; // present while more remain
}

export const operatorKeys = {
  stats: ["operator", "stats"] as const,
  tenants: (q: string, status: string) => ["operator", "tenants", q, status] as const,
};

function operatorEndpoints(api: ApiClient) {
  return {
    stats: () => api.get<Stats>("/admin/v1/stats"),
    /** By slug, 50 at a time; status "" is every status but deleted. */
    tenants: (query: { q: string; status: string; cursor: string }) => {
      const p = new URLSearchParams();
      for (const [k, v] of Object.entries(query)) if (v) p.set(k, v);
      return api.get<TenantList>(`/admin/v1/tenants${p.size ? `?${p}` : ""}`);
    },
  };
}

export function useOperatorApi() {
  const { ep } = useApp();
  return useMemo(() => operatorEndpoints(ep.client), [ep]);
}
