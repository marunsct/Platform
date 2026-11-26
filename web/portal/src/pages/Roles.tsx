// SPDX-License-Identifier: Apache-2.0
// Each app's roles, to read. Roles apply in every organisation, so they are changed in the operator area.
import { useState, type ReactNode } from "react";
import { Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { ShieldCheck } from "lucide-react";
import { useApp } from "../app/context";
import { keys, useCurrentTenant } from "../app/queries";
import { Card, PageHeader, QueryView } from "../app/states";
import type { App, PermissionDef, Role } from "../lib/types";
import { Badge, EmptyState, cx } from "../ui";

export function catalogue(app: App, roles: Role[]): PermissionDef[] {
  if (app.manifest.permissions?.length) return app.manifest.permissions;
  const names = [...new Set(roles.flatMap((r) => r.permissions))].sort();
  return names.map((name) => ({ name }));
}

/** An app's roles, read-only; the operator area adds a toolbar button and actions on each role. */
export function AppRoles({ app, toolbar, actions }: { app: App; toolbar?: (perms: PermissionDef[]) => ReactNode; actions?: (role: Role, perms: PermissionDef[]) => ReactNode }) {
  const { ep } = useApp();
  const roles = useQuery({ queryKey: keys.roles(app.slug), queryFn: () => ep.roles(app.slug) });
  return (
    <QueryView query={roles}>
      {(list) => {
        const perms = catalogue(app, list);
        return (
          <div className="flex flex-col gap-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <p className="text-[13px] text-fg-muted">
                {list.length} role{list.length === 1 ? "" : "s"} · {perms.length} permission{perms.length === 1 ? "" : "s"} in the catalogue
              </p>
              {toolbar?.(perms)}
            </div>
            {list.length === 0 ? (
              <EmptyState icon={<ShieldCheck />} title="No roles" />
            ) : (
              list.map((r) => (
                <Card key={r.name} className="p-4">
                  <div className="flex flex-wrap items-start gap-2">
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="font-medium text-fg">{r.name}</span>
                        {r.is_default ? <Badge tone="accent">default</Badge> : null}
                        {app.manifest.owner_role === r.name ? <Badge tone="accent">owners and admins</Badge> : null}
                        <Badge>{r.origin === "manifest" ? (r.edited ? "manifest, edited" : "from manifest") : "custom"}</Badge>
                      </div>
                      {r.description ? <p className="mt-1 text-[13px] text-fg-muted">{r.description}</p> : null}
                    </div>
                    {actions?.(r, perms)}
                  </div>
                  <div className="mt-3 flex flex-wrap gap-1">
                    {r.permissions.length === 0 ? <span className="text-xs text-fg-subtle">No permissions</span> : null}
                    {r.permissions.map((p) => (
                      <span key={p} title={perms.find((x) => x.name === p)?.description} className="rounded border border-border bg-bg-subtle px-1.5 py-0.5 font-mono text-[11px] text-fg-muted">
                        {p}
                      </span>
                    ))}
                  </div>
                </Card>
              ))
            )}
          </div>
        );
      }}
    </QueryView>
  );
}

export function RolesPage() {
  const { ep } = useApp();
  const { tid, operator } = useCurrentTenant();
  const apps = useQuery({ queryKey: keys.apps, queryFn: ep.apps, staleTime: 300_000 });
  const tenantApps = useQuery({ queryKey: keys.tenantApps(tid), queryFn: () => ep.tenantApps(tid) });
  const [selected, setSelected] = useState<string | null>(null);
  return (
    <>
      <PageHeader
        title="Roles"
        description="Each app's roles and the permissions they grant. Grant roles to members under App access."
        actions={
          operator ? (
            <Link to="/operator/apps" className="text-[13px] text-accent hover:underline">
              Edit roles under Installation
            </Link>
          ) : undefined
        }
      />
      <QueryView query={apps}>
        {(all) => {
          if (all.length === 0) return <EmptyState icon={<ShieldCheck />} title="No apps registered" />;
          const enabled = new Set((tenantApps.data ?? []).filter((t) => t.status === "enabled").map((t) => t.app));
          const sorted = [...all].sort((a, b) => Number(enabled.has(b.slug)) - Number(enabled.has(a.slug)) || a.name.localeCompare(b.name));
          const current = sorted.find((a) => a.slug === selected) ?? sorted[0]!;
          return (
            <>
              <div role="tablist" aria-label="Apps" className="mb-5 flex gap-1 overflow-x-auto border-b border-border">
                {sorted.map((a) => (
                  <button
                    key={a.slug}
                    role="tab"
                    aria-selected={a.slug === current.slug}
                    onClick={() => setSelected(a.slug)}
                    className={cx(
                      "-mb-px flex h-9 items-center gap-1.5 border-b-2 px-3 text-[13px] whitespace-nowrap",
                      a.slug === current.slug ? "border-accent font-medium text-fg" : "border-transparent text-fg-muted hover:text-fg",
                    )}
                  >
                    {a.name}
                    {!enabled.has(a.slug) ? <span className="text-[11px] text-fg-subtle">(off)</span> : null}
                  </button>
                ))}
              </div>
              <AppRoles key={current.slug} app={current} />
            </>
          );
        }}
      </QueryView>
    </>
  );
}
