// SPDX-License-Identifier: Apache-2.0
// What an organisation uses of what it may use, for its Settings and for its record in the operator area.
import { useAppName } from "./appName";
import type { Entitlements } from "../lib/types";
import { Badge, Table, Td, Th, THead, Tr } from "../ui";

function rows(e: Entitlements, appName: (slug: string) => string) {
  const { limits, usage } = e;
  const count = (label: string, used: number, max: number | undefined) => ({
    label,
    used: String(used),
    limit: max === undefined || max < 0 ? "no limit" : String(max),
    full: max !== undefined && max >= 0 && used >= max,
  });
  const apps = limits.apps === undefined || limits.apps.includes("*") ? "any app" : limits.apps.map(appName).join(", ") || "none";
  return [
    count("Members", usage.members, limits.max_members),
    count("Workspaces", usage.workspaces, limits.max_workspaces),
    count("Agents", usage.agents, limits.max_agents),
    { label: "Apps enabled", used: usage.apps.map(appName).join(", ") || "none", limit: apps, full: false },
    ...usage.meters.map((m) => ({
      label: `${m.meter} per ${m.period}`,
      used: String(m.used),
      limit: m.limit === null || m.limit < 0 ? "no limit" : `${m.limit}${m.hard ? "" : " (soft)"}`,
      full: m.limit !== null && m.limit >= 0 && m.used >= m.limit,
    })),
  ];
}

/** What is counted against a limit, for the bars above the table. */
export function usageMeters({ limits, usage }: Entitlements): { label: string; used: number; limit: number | null }[] {
  const limit = (max: number | null | undefined) => (max === null || max === undefined || max < 0 ? null : max);
  return [
    { label: "Members", used: usage.members, limit: limit(limits.max_members) },
    { label: "Workspaces", used: usage.workspaces, limit: limit(limits.max_workspaces) },
    { label: "Agents", used: usage.agents, limit: limit(limits.max_agents) },
    ...usage.meters.map((m) => ({ label: `${m.meter} per ${m.period}`, used: m.used, limit: limit(m.limit) })),
  ];
}

export function UsageTable({ entitlements }: { entitlements: Entitlements }) {
  const appName = useAppName();
  return (
    <Table>
      <THead>
        <tr>
          <Th>What</Th>
          <Th>Used</Th>
          <Th>Limit</Th>
        </tr>
      </THead>
      <tbody>
        {rows(entitlements, appName).map((r) => (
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
  );
}
