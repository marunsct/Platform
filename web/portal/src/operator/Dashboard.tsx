// SPDX-License-Identifier: Apache-2.0
// The installation at a glance: how many there are of each, which organisations want a look, and the apps; on a fresh
// one, what to do first.
import { useState, type ReactNode } from "react";
import { Link, useNavigate } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { AppWindow, Building2, Users } from "lucide-react";
import { useAppName } from "../app/appName";
import { PageHeader, QueryView, formatDate } from "../app/states";
import { Button, Card, DataTable, EmptyState, InlineAlert, Section, StatusBadge } from "../ui";
import { operatorKeys, useOperatorApi, type TenantSummary } from "./api";
import { ManifestDialog } from "./AppManifest";
import { GettingStarted } from "./GettingStarted";
import { NewTenantDialog } from "./NewTenant";
import { TENANT_STATUSES, statusLabel } from "./status";

const link = "rounded-sm hover:text-accent-text hover:underline";

function Count({ label, total, icon: Icon, children }: { label: string; total: ReactNode; icon: typeof Users; children?: ReactNode }) {
  return (
    <Card className="p-4">
      <section aria-label={label}>
        <h2 className="flex items-center gap-2 text-small text-fg-muted">
          <Icon className="size-3.5" aria-hidden /> {label}
        </h2>
        <div className="mt-2 text-display text-fg tabular-nums">{total}</div>
        {children}
      </section>
    </Card>
  );
}

const WEEK = 7 * 86_400_000;
const SHOWN = 5;

/** Suspended tenants, and those whose data is purged within a week. Nothing is shown while there is nothing. */
function NeedsAttention({ suspendedCount }: { suspendedCount: number }) {
  const api = useOperatorApi();
  const useTenantsIn = (status: string) => useQuery({ queryKey: operatorKeys.attention(status), queryFn: () => api.tenants({ q: "", status, cursor: "" }) });
  const suspended = useTenantsIn("suspended").data?.items ?? [];
  const pending = useTenantsIn("pending_deletion").data?.items ?? [];
  const soon = pending.filter((t) => t.purge_after && Date.parse(t.purge_after) - Date.now() <= WEEK);
  const items: { t: TenantSummary; words: string }[] = [
    ...soon.map((t) => ({ t, words: `data is purged on ${formatDate(t.purge_after)}` })),
    ...suspended.slice(0, SHOWN).map((t) => ({ t, words: "suspended" })),
  ];
  if (!items.length) return null;
  const more = Math.max(suspendedCount, suspended.length) - Math.min(suspended.length, SHOWN);
  return (
    <Section title="Needs attention">
      <Card>
        <ul className="divide-y divide-border">
          {items.map(({ t, words }) => (
            <li key={t.id} className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 px-4 py-3">
              <Link to="/operator/tenants/$tenantId" params={{ tenantId: t.id }} className="font-medium text-accent-text hover:underline">
                {t.name}
              </Link>
              <span className="text-small text-fg-muted">{words}</span>
            </li>
          ))}
          {more > 0 ? (
            <li className="px-4 py-3 text-small">
              <Link to="/operator/tenants" search={{ status: "suspended" }} className="text-accent-text hover:underline">
                {more} more suspended
              </Link>
            </li>
          ) : null}
        </ul>
      </Card>
    </Section>
  );
}

function ByStatus({ counts, render }: { counts: Record<string, number>; render: (status: string, words: string) => ReactNode }) {
  const list = Object.entries(counts).filter(([k]) => k !== "total");
  if (!list.length) return null;
  return (
    <ul className="mt-2 flex flex-col gap-0.5 text-small text-fg-muted">
      {list.map(([status, n]) => (
        <li key={status}>{render(status, `${n} ${statusLabel(status)}`)}</li>
      ))}
    </ul>
  );
}

export function DashboardPage() {
  const api = useOperatorApi();
  const navigate = useNavigate();
  const appName = useAppName();
  const stats = useQuery({ queryKey: operatorKeys.stats, queryFn: api.stats });
  const [registering, setRegistering] = useState(false);
  const [creating, setCreating] = useState(false);
  return (
    <>
      <PageHeader title="Dashboard" description="Organisations, users and apps of this installation." />
      <QueryView query={stats}>
        {(s) => (
          <div className="flex flex-col gap-8">
            {s.operator_second_factor === "off" ? (
              <InlineAlert tone="warning" role="note">
                Operators sign in without a second factor (<span className="font-mono">MATURA_OPERATOR_SECOND_FACTOR=off</span>).
              </InlineAlert>
            ) : null}
            <GettingStarted
              steps={[
                { label: "Register your first app", why: "From its manifest: its sign-in, roles and permissions.", done: s.apps.total > 0, run: () => setRegistering(true) },
                { label: "Create an organisation", why: "For your first customer; you invite its owner.", done: (s.tenants.total ?? 0) > 0, run: () => setCreating(true) },
              ]}
            />
            <div className="grid gap-3 sm:grid-cols-2">
              <Count
                label="Organisations"
                icon={Building2}
                total={
                  <Link to="/operator/tenants" className={link}>
                    {s.tenants.total ?? 0}
                    <span className="sr-only"> organisations in all</span>
                  </Link>
                }
              >
                {s.tenants.total ? null : (
                  <Button size="sm" className="mt-2" onClick={() => setCreating(true)}>
                    Create an organisation
                  </Button>
                )}
                <ByStatus
                  counts={s.tenants}
                  render={(status, words) =>
                    TENANT_STATUSES.includes(status) ? (
                      <Link to="/operator/tenants" search={{ status }} className={link}>
                        {words}
                      </Link>
                    ) : (
                      words
                    )
                  }
                />
              </Count>
              <Count
                label="Users"
                icon={Users}
                total={
                  <Link to="/operator/users" className={link}>
                    {s.users.total ?? 0}
                    <span className="sr-only"> users in all</span>
                  </Link>
                }
              >
                <ByStatus counts={s.users} render={(_, words) => words} />
              </Count>
            </div>
            <NeedsAttention suspendedCount={s.tenants.suspended ?? 0} />
            <Section
              title="Apps"
              description={
                <Link to="/operator/apps" className={link}>
                  {s.apps.total} registered
                </Link>
              }
            >
              <DataTable
                label="Apps"
                rows={s.apps.items}
                rowKey={(a) => a.app}
                empty={<EmptyState icon={<AppWindow />} title="No apps registered" action={<Button onClick={() => setRegistering(true)}>Register your first app</Button>} />}
                columns={[
                  {
                    id: "app",
                    header: "App",
                    priority: 1,
                    cell: (a) => (
                      <Link to="/operator/apps/$slug" params={{ slug: a.app }} className="font-medium text-accent-text hover:underline">
                        {appName(a.app)}
                      </Link>
                    ),
                  },
                  { id: "status", header: "Status", cell: (a) => <StatusBadge kind="app" status={a.status} /> },
                  { id: "tenants", header: "Organisations using it", align: "right", className: "tabular-nums", cell: (a) => a.tenants },
                ]}
              />
            </Section>
          </div>
        )}
      </QueryView>
      <ManifestDialog
        open={registering}
        onClose={() => setRegistering(false)}
        onApplied={(r) => void navigate({ to: "/operator/apps/$slug", params: { slug: r.app.slug } })}
      />
      <NewTenantDialog open={creating} onClose={() => setCreating(false)} />
    </>
  );
}
