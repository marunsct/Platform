// SPDX-License-Identifier: Apache-2.0
// What a tenant may use and uses, and where its data is: read-only.
import { useQuery } from "@tanstack/react-query";
import { Database } from "lucide-react";
import { useApp } from "../app/context";
import { keys } from "../app/queries";
import { QueryView } from "../app/states";
import { Badge, EmptyState, Table, Td, Th, THead, Tr } from "../ui";
import { operatorKeys, useOperatorApi, type Entitlements } from "./api";
import { ChangePlan } from "./TenantPlan";

function rows(e: Entitlements) {
  const { limits, usage } = e;
  const count = (label: string, used: number, max: number | undefined) => ({
    label,
    used: String(used),
    limit: max === undefined || max < 0 ? "no limit" : String(max),
    full: max !== undefined && max >= 0 && used >= max,
  });
  const apps = limits.apps === undefined || limits.apps.includes("*") ? "any app" : limits.apps.join(", ") || "none";
  return [
    count("Members", usage.members, limits.max_members),
    count("Workspaces", usage.workspaces, limits.max_workspaces),
    count("Agents", usage.agents, limits.max_agents),
    { label: "Apps enabled", used: usage.apps.join(", ") || "none", limit: apps, full: false },
    ...usage.meters.map((m) => ({
      label: `${m.meter} per ${m.period}`,
      used: String(m.used),
      limit: m.limit === null || m.limit < 0 ? "no limit" : `${m.limit}${m.hard ? "" : " (soft)"}`,
      full: m.limit !== null && m.limit >= 0 && m.used >= m.limit,
    })),
  ];
}

export function TenantUsage({ tid, editable }: { tid: string; editable: boolean }) {
  const api = useOperatorApi();
  const entitlements = useQuery({ queryKey: operatorKeys.entitlements(tid), queryFn: () => api.entitlements(tid) });
  return (
    <section aria-label="Usage and limits" className="mt-8">
      <h2 className="mb-3 text-sm font-semibold text-fg">Usage and limits</h2>
      <QueryView query={entitlements} rows={3}>
        {(e) => (
          <>
            <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
              <p className="text-[13px] text-fg-muted">
                Plan: {e.plan ? e.plan.name || e.plan.id : "none"}
                {e.overrides && Object.keys(e.overrides).length ? ", with limits of its own for this tenant" : ""}
              </p>
              {editable ? <ChangePlan tid={tid} current={e} /> : null}
            </div>
            <Table>
              <THead>
                <tr>
                  <Th>What</Th>
                  <Th>Used</Th>
                  <Th>Limit</Th>
                </tr>
              </THead>
              <tbody>
                {rows(e).map((r) => (
                  <Tr key={r.label}>
                    <Td className="text-fg">{r.label}</Td>
                    <Td className="tabular-nums">
                      {r.used} {r.full ? <Badge tone="warning">at the limit</Badge> : null}
                    </Td>
                    <Td className="text-fg-muted tabular-nums">{r.limit}</Td>
                  </Tr>
                ))}
              </tbody>
            </Table>
          </>
        )}
      </QueryView>
    </section>
  );
}

export function TenantPlacements({ tid }: { tid: string }) {
  const api = useOperatorApi();
  const { ep } = useApp();
  const placements = useQuery({ queryKey: operatorKeys.placements(tid), queryFn: () => api.placements(tid) });
  const apps = useQuery({ queryKey: keys.apps, queryFn: ep.apps });
  const appName = (id: string) => apps.data?.find((a) => a.id === id)?.slug ?? id.slice(0, 8);
  return (
    <section aria-label="Data placements" className="mt-8">
      <h2 className="mb-3 text-sm font-semibold text-fg">Data placements</h2>
      <QueryView query={placements} rows={2}>
        {(list) =>
          list.length === 0 ? (
            <EmptyState icon={<Database />} title="No data placements">
              An app gets one when the tenant enables it.
            </EmptyState>
          ) : (
            <Table>
              <THead>
                <tr>
                  <Th>App</Th>
                  <Th>State</Th>
                  <Th>Mode</Th>
                  <Th className="hidden sm:table-cell">Where</Th>
                </tr>
              </THead>
              <tbody>
                {list.map((p) => (
                  <Tr key={p.id}>
                    <Td className="font-medium text-fg">{appName(p.app_id)}</Td>
                    <Td>
                      <Badge tone={p.state === "ready" ? "success" : p.state === "failed" ? "danger" : "neutral"}>{p.state}</Badge>
                      {p.error ? <div className="max-w-xs text-xs break-words text-danger">{p.error}</div> : null}
                    </Td>
                    <Td className="text-fg-muted">
                      {p.mode}, managed by the {p.manager}
                    </Td>
                    <Td className="hidden text-fg-muted sm:table-cell">{[p.location_label, p.database_name, p.schema_name].filter(Boolean).join(" / ") || "—"}</Td>
                  </Tr>
                ))}
              </tbody>
            </Table>
          )
        }
      </QueryView>
    </section>
  );
}
