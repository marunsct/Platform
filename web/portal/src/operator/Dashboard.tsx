// SPDX-License-Identifier: Apache-2.0
import { useQuery } from "@tanstack/react-query";
import { AppWindow, Building2, Users } from "lucide-react";
import { Card, PageHeader, QueryView } from "../app/states";
import { Badge, EmptyState, Table, Td, Th, THead, Tr } from "../ui";
import { operatorKeys, useOperatorApi } from "./api";

function Count({ label, counts, icon: Icon }: { label: string; counts: Record<string, number>; icon: typeof Users }) {
  const byStatus = Object.entries(counts).filter(([k]) => k !== "total");
  return (
    <Card className="p-4">
      <section aria-label={label}>
        <h2 className="flex items-center gap-2 text-xs text-fg-muted">
          <Icon className="size-3.5" aria-hidden /> {label}
        </h2>
        <div className="mt-2 text-2xl font-semibold tracking-tight text-fg tabular-nums">{counts.total ?? 0}</div>
        {byStatus.length ? (
          <ul className="mt-2 flex flex-col gap-0.5 text-xs text-fg-muted">
            {byStatus.map(([status, n]) => (
              <li key={status}>
                {n} {status.replace(/_/g, " ")}
              </li>
            ))}
          </ul>
        ) : null}
      </section>
    </Card>
  );
}

export function DashboardPage() {
  const api = useOperatorApi();
  const stats = useQuery({ queryKey: operatorKeys.stats, queryFn: api.stats });
  return (
    <>
      <PageHeader title="Dashboard" description="Organisations, users and apps of this installation." />
      <QueryView query={stats}>
        {(s) => (
          <>
            <div className="grid gap-3 sm:grid-cols-3">
              <Count label="Organisations" icon={Building2} counts={s.tenants} />
              <Count label="Users" icon={Users} counts={s.users} />
              <Count label="Apps" icon={AppWindow} counts={{ total: s.apps.total }} />
            </div>
            <h2 className="mt-8 mb-3 text-sm font-semibold text-fg">Apps</h2>
            {s.apps.items.length === 0 ? (
              <EmptyState icon={<AppWindow />} title="No apps registered" />
            ) : (
              <Table>
                <THead>
                  <tr>
                    <Th>App</Th>
                    <Th>Status</Th>
                    <Th className="text-right">Organisations using it</Th>
                  </tr>
                </THead>
                <tbody>
                  {s.apps.items.map((a) => (
                    <Tr key={a.app}>
                      <Td className="font-medium text-fg">{a.app}</Td>
                      <Td>
                        <Badge tone={a.status === "active" ? "success" : "neutral"}>{a.status}</Badge>
                      </Td>
                      <Td className="text-right tabular-nums">{a.tenants}</Td>
                    </Tr>
                  ))}
                </tbody>
              </Table>
            )}
          </>
        )}
      </QueryView>
    </>
  );
}
