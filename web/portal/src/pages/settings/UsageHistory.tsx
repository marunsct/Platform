// SPDX-License-Identifier: Apache-2.0
// What the apps' meters counted by month, under "Plan and usage" in Settings. Loaded when asked for.
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useApp } from "../../app/context";
import { QueryView } from "../../app/states";
import type { MeterUse, UsageHistory as History } from "../../lib/types";
import { Button, Table, Td, Th, THead } from "../../ui";
import { locale } from "../../i18n";

const FEW = 6;
const ALL = 12;

/** The first of this month and of those before it, newest first. Months are maturad's: in UTC, wherever the reader is. */
function lastMonths(n: number): Date[] {
  const now = new Date();
  return Array.from({ length: n }, (_, i) => new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() - i, 1)));
}

const yearAndMonth = (d: Date) => d.toISOString().slice(0, 7);
const heading = (d: Date) => d.toLocaleDateString(locale, { month: "short", year: "numeric", timeZone: "UTC" });

/** The meters of each app, both by name. */
function byApp({ months, apps }: History) {
  const meters = new Map<string, MeterUse>(months.flatMap((m) => m.meters.map((u) => [u.meter, u] as const)));
  const groups = new Map<string, MeterUse[]>();
  for (const u of meters.values()) groups.set(u.app, [...(groups.get(u.app) ?? []), u]);
  return [...groups]
    .map(([slug, list]) => ({ slug, name: apps[slug] ?? slug, meters: list.sort((a, b) => a.name.localeCompare(b.name)) }))
    .sort((a, b) => a.name.localeCompare(b.name));
}

function Months({ history }: { history: History }) {
  const [all, setAll] = useState(false);
  const columns = lastMonths(all ? ALL : FEW);
  const used = new Map(history.months.map((m) => [m.start.slice(0, 7), new Map(m.meters.map((u) => [u.meter, u.used]))]));
  // the names stay in sight while the months scroll
  const first = "sticky left-0 bg-bg-elevated";
  return (
    <>
      <Table label="Usage by month">
        <THead>
          <tr>
            {/* not Th, whose own position would undo this one; above the months, which have one too */}
            <th scope="col" className="sticky left-0 z-10 h-9 bg-bg-subtle px-3 font-medium">
              Meter
            </th>
            {columns.map((d) => (
              <Th key={yearAndMonth(d)} className="text-right whitespace-nowrap">
                {heading(d)}
              </Th>
            ))}
          </tr>
        </THead>
        {byApp(history).map((app) => (
          <tbody key={app.slug} className="border-b border-border last:border-b-0">
            <tr>
              <th scope="rowgroup" className={`${first} px-3 pt-2 text-small font-medium text-fg-muted`}>
                {app.name}
              </th>
              <td colSpan={columns.length} />
            </tr>
            {app.meters.map((m) => (
              <tr key={m.meter}>
                <th scope="row" className={`${first} h-(--row-h) px-3 font-normal text-fg`}>
                  {m.name}
                </th>
                {columns.map((d) => (
                  <Td key={yearAndMonth(d)} className="text-right tabular-nums">
                    {used.get(yearAndMonth(d))?.get(m.meter)?.toLocaleString() ?? "–"}
                  </Td>
                ))}
              </tr>
            ))}
          </tbody>
        ))}
      </Table>
      <div>
        <Button size="sm" onClick={() => setAll(!all)}>
          {all ? `Show ${FEW}` : `Show ${ALL}`}
        </Button>
      </div>
    </>
  );
}

export function UsageHistory({ tid }: { tid: string }) {
  const { ep } = useApp();
  const history = useQuery({
    queryKey: ["tenant", tid, "usage"],
    queryFn: () => ep.client.get<History>(`/v1/tenants/${encodeURIComponent(tid)}/usage?months=${ALL}`),
  });
  return (
    <QueryView query={history} forbidden="see what was used" rows={3}>
      {(h) => {
        const thisMonth = yearAndMonth(lastMonths(1)[0]!);
        return (
          <div className="flex flex-col gap-3">
            {h.months.some((m) => m.start.slice(0, 7) < thisMonth) ? <Months history={h} /> : <p className="text-body text-fg-muted">Nothing was counted before this month.</p>}
            {h.totals.length ? (
              <p className="text-small text-fg-muted">
                Counted without a period: {h.totals.map((u) => `${u.name} of ${h.apps[u.app] ?? u.app}, ${u.used.toLocaleString()}`).join("; ")}.
              </p>
            ) : null}
            <p className="text-small text-fg-muted">A meter counted per day is added up by month. Usage older than what this installation keeps is not shown.</p>
          </div>
        );
      }}
    </QueryView>
  );
}
