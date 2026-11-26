// SPDX-License-Identifier: Apache-2.0
// The operator area's API calls (/admin/v1 and the tenant routes operators have operator scope on). They live here,
// not in lib/endpoints.ts, so that they load with the area.
import { useMemo } from "react";
import { useApp } from "../app/context";
import type { ApiClient } from "../lib/api";

export interface Stats {
  tenants: Record<string, number>; // by status, plus "total"
  users: Record<string, number>;
  apps: { total: number; items: { app: string; status: string; tenants: number }[] };
}

export const operatorKeys = {
  stats: ["operator", "stats"] as const,
};

function operatorEndpoints(api: ApiClient) {
  return {
    stats: () => api.get<Stats>("/admin/v1/stats"),
  };
}

export function useOperatorApi() {
  const { ep } = useApp();
  return useMemo(() => operatorEndpoints(ep.client), [ep]);
}
