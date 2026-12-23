// SPDX-License-Identifier: Apache-2.0
// Each app's roles, to read. Roles apply in every organisation, so they are changed in the operator area.
import { useState, type ReactNode } from "react";
import { Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { Search, ShieldCheck } from "lucide-react";
import { useApp } from "../app/context";
import { keys, queries, useCurrentTenant } from "../app/queries";
import { Card, PageHeader, QueryView } from "../app/states";
import type { App, PermissionDef, Role } from "../lib/types";
import { Badge, EmptyState, FilterBar, Tabs, Tooltip } from "../ui";
import { usePageSearch } from "./usePageSearch";

/** Above this many permissions in an app's catalogue there is a field to find one. */
const FILTER_ABOVE = 20;

export function catalogue(app: App, roles: Role[]): PermissionDef[] {
  if (app.manifest.permissions?.length) return app.manifest.permissions;
  const names = [...new Set(roles.flatMap((r) => r.permissions))].sort();
  return names.map((name) => ({ name }));
}

/** Permissions by what their names start with ("doc" of "doc.read" and "doc:write"), in the order they came. */
export function byPrefix(permissions: string[]): [string, string[]][] {
  const groups = new Map<string, string[]>();
  for (const p of permissions) {
    const prefix = /^[^.:]+(?=[.:])/.exec(p)?.[0] ?? "";
    groups.set(prefix, [...(groups.get(prefix) ?? []), p]);
  }
  return [...groups];
}

function Permission({ name, description }: { name: string; description?: string }) {
  const chip = (
    <span tabIndex={description ? 0 : undefined} className="rounded-sm border border-border bg-bg-subtle px-1.5 py-0.5 font-mono text-caption font-normal break-all text-fg-muted">
      {name}
    </span>
  );
  return description ? <Tooltip label={description}>{chip}</Tooltip> : chip;
}

function Permissions({ list, perms }: { list: string[]; perms: PermissionDef[] }) {
  const groups = byPrefix(list);
  return (
    <div className="mt-3 flex flex-col gap-2">
      {groups.map(([prefix, names]) => (
        <div key={prefix} role={prefix && groups.length > 1 ? "group" : undefined} aria-label={prefix && groups.length > 1 ? `${prefix} permissions` : undefined} className="flex flex-wrap items-center gap-1">
          {names.map((p) => (
            <Permission key={p} name={p} description={perms.find((x) => x.name === p)?.description} />
          ))}
        </div>
      ))}
    </div>
  );
}

/** An app's roles, read-only; the operator area adds a toolbar button and actions on each role. */
export function AppRoles({
  app,
  toolbar,
  actions,
  filter,
  onFilter,
}: {
  app: App;
  toolbar?: (perms: PermissionDef[]) => ReactNode;
  actions?: (role: Role, perms: PermissionDef[]) => ReactNode;
  /** The permission filter, where the page keeps it in its address; else it is kept here. */
  filter?: string;
  onFilter?: (filter: string) => void;
}) {
  const { ep } = useApp();
  const roles = useQuery({ queryKey: keys.roles(app.slug), queryFn: () => ep.roles(app.slug) });
  const [own, setOwn] = useState("");
  const typed = onFilter ? (filter ?? "") : own;
  const setTyped = onFilter ?? setOwn;
  return (
    <QueryView query={roles}>
      {(list) => {
        const perms = catalogue(app, list);
        const filterable = perms.length > FILTER_ABOVE;
        const needle = filterable ? typed.trim().toLowerCase() : "";
        const shown = list
          .map((r) => ({ role: r, permissions: needle ? r.permissions.filter((p) => p.toLowerCase().includes(needle)) : r.permissions }))
          .filter((r) => !needle || r.permissions.length);
        return (
          <div className="flex flex-col gap-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <p className="text-body text-fg-muted">
                {list.length} role{list.length === 1 ? "" : "s"} · {perms.length} permission{perms.length === 1 ? "" : "s"} in the catalogue
              </p>
              {toolbar?.(perms)}
            </div>
            {filterable ? (
              <FilterBar
                className="mb-0"
                fields={[{ type: "search", name: "q", label: "Filter permissions", placeholder: "Part of a permission's name" }]}
                values={{ q: typed }}
                onChange={(v) => setTyped(v.q ?? "")}
              />
            ) : null}
            {list.length === 0 ? (
              <EmptyState icon={<ShieldCheck />} title="No roles" />
            ) : shown.length === 0 ? (
              <EmptyState icon={<Search />} title="No permission matches">
                Try another part of its name.
              </EmptyState>
            ) : (
              shown.map(({ role: r, permissions }) => (
                <Card key={r.name} role="group" aria-label={r.name} className="p-4">
                  <div className="flex flex-wrap items-start gap-2">
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <h2 className="text-heading break-words text-fg">{r.name}</h2>
                        {r.is_default ? <Badge tone="accent">suggested</Badge> : null}
                        {app.manifest.owner_role === r.name ? <Badge tone="accent">owners</Badge> : null}
                        <Badge>{r.origin === "manifest" ? (r.edited ? "manifest, edited" : "from manifest") : "custom"}</Badge>
                      </div>
                      {r.description ? <p className="mt-1 text-body text-fg-muted">{r.description}</p> : null}
                    </div>
                    {actions?.(r, perms)}
                  </div>
                  {permissions.length ? <Permissions list={permissions} perms={perms} /> : <p className="mt-3 text-small text-fg-muted">No permissions</p>}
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
  const apps = useQuery(queries.apps(ep));
  const tenantApps = useQuery(queries.tenantApps(ep, tid));
  const [search, setSearch] = usePageSearch<{ app?: string; q?: string }>();
  return (
    <>
      <PageHeader
        title="Roles"
        description="Each app's roles and the permissions they grant. Grant roles to members under App access."
        actions={
          operator ? (
            <Link to="/operator/apps" className="rounded-sm text-body font-medium text-accent-text hover:underline">
              Edit roles under Installation
            </Link>
          ) : undefined
        }
      />
      <QueryView query={apps}>
        {(listed) => {
          // an app never enabled here is listed by name, for App access; its roles are for operators to read
          const has = tenantApps.data && !operator ? new Set(tenantApps.data.map((t) => t.app)) : undefined;
          const all = has ? listed.filter((a) => has.has(a.slug)) : listed;
          if (all.length === 0) return <EmptyState icon={<ShieldCheck />} title={listed.length ? "No app is enabled here" : "No apps registered"} />;
          const enabled = new Set((tenantApps.data ?? []).filter((t) => t.status === "enabled").map((t) => t.app));
          const sorted = [...all].sort((a, b) => Number(enabled.has(b.slug)) - Number(enabled.has(a.slug)) || a.name.localeCompare(b.name));
          const current = sorted.find((a) => a.slug === search.app) ?? sorted[0]!;
          return (
            <Tabs
              label="Apps"
              tabs={sorted.map((a) => ({
                id: a.slug,
                label: (
                  <>
                    {a.name}
                    {!enabled.has(a.slug) ? <span className="text-caption font-normal text-fg-muted">(off)</span> : null}
                  </>
                ),
              }))}
              value={current.slug}
              onChange={(app) => setSearch({ app, q: undefined })}
            >
              <AppRoles key={current.slug} app={current} filter={search.q} onFilter={(q) => setSearch({ q })} />
            </Tabs>
          );
        }}
      </QueryView>
    </>
  );
}
