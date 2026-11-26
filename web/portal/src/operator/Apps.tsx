// SPDX-License-Identifier: Apache-2.0
// The apps of the installation, and one app: its manifest, the organisations using it, roles, secrets and webhooks.
// Changes here apply in every organisation using the app.
import { useState, type ReactNode } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AppWindow, ArrowLeft, Building2, Plus, Upload } from "lucide-react";
import { useApp } from "../app/context";
import { keys } from "../app/queries";
import { Card, LoadingRows, PageHeader, QueryView, ErrorState, errorText } from "../app/states";
import type { App, PermissionDef, Role } from "../lib/types";
import { AppRoles } from "../pages/Roles";
import { NotFoundPage } from "../pages/NotFound";
import { Badge, Button, ConfirmDialog, Dialog, EmptyState, Field, Input, Table, Td, Th, THead, Tr, useToast } from "../ui";
import { operatorKeys, useOperatorApi } from "./api";
import { ManifestDialog } from "./AppManifest";
import { AppSecrets } from "./AppSecrets";
import { AppWebhooks } from "./AppWebhooks";
import { TenantStatus } from "./status";

function useApps() {
  const { ep } = useApp();
  return useQuery({ queryKey: keys.apps, queryFn: ep.apps });
}

export function AppsAdminPage() {
  const api = useOperatorApi();
  const apps = useApps();
  const stats = useQuery({ queryKey: operatorKeys.stats, queryFn: api.stats });
  const navigate = useNavigate();
  const [registering, setRegistering] = useState(false);
  const using = new Map(stats.data?.apps.items.map((a) => [a.app, a.tenants]));
  const register = (
    <Button variant="primary" icon={<Upload className="size-3.5" />} onClick={() => setRegistering(true)}>
      Register app
    </Button>
  );
  return (
    <>
      <PageHeader title="Apps" description="The apps registered in this installation, and how many organisations use each." actions={register} />
      <QueryView query={apps}>
        {(all) =>
          all.length === 0 ? (
            <EmptyState icon={<AppWindow />} title="No apps registered">
              Register an app from its manifest, here or with <span className="font-mono">matura app apply</span>.
            </EmptyState>
          ) : (
            <Table>
              <THead>
                <tr>
                  <Th>App</Th>
                  <Th>Status</Th>
                  <Th className="text-right">Tenants using it</Th>
                </tr>
              </THead>
              <tbody>
                {all.map((a) => (
                  <Tr key={a.slug}>
                    <Td>
                      <Link to="/operator/apps/$slug" params={{ slug: a.slug }} className="font-medium text-accent hover:underline">
                        {a.name}
                      </Link>
                      <div className="font-mono text-xs text-fg-muted">{a.slug}</div>
                    </Td>
                    <Td>
                      <Badge tone={a.status === "active" ? "success" : "neutral"}>{a.status}</Badge>
                    </Td>
                    <Td className="text-right tabular-nums">{using.get(a.slug) ?? "—"}</Td>
                  </Tr>
                ))}
              </tbody>
            </Table>
          )
        }
      </QueryView>
      <ManifestDialog
        open={registering}
        onClose={() => setRegistering(false)}
        onApplied={(r) => void navigate({ to: "/operator/apps/$slug", params: { slug: r.app.slug } })}
      />
    </>
  );
}

/** The databases the app asks for: "main" is what tenancy describes, and an app may ask for none. */
function databases(app: App): string {
  const m = app.manifest;
  const list = (m.services ?? []).filter((s) => s.name !== "main").map((s) => `${s.name} (${s.modes?.join(", ") ?? s.kind})`);
  if (m.tenancy?.modes?.length) list.unshift(`main (${m.tenancy.modes.join(", ")})`);
  return list.join("; ") || "none";
}

function Record({ app }: { app: App }) {
  const rows: [string, ReactNode][] = [
    ["Address name", <span className="font-mono text-xs">{app.slug}</span>],
    ["Client id", <span className="font-mono text-xs">{app.client_id}</span>],
    ["Default role", app.manifest.default_role || "none"],
    ["Role of owners and admins", app.manifest.owner_role || "none"],
    ["Databases", databases(app)],
  ];
  return (
    <Card>
      <dl className="divide-y divide-border">
        {rows.map(([k, v]) => (
          <div key={k} className="flex items-center justify-between gap-4 px-4 py-3">
            <dt className="text-fg-muted">{k}</dt>
            <dd className="min-w-0 text-right break-words text-fg">{v}</dd>
          </div>
        ))}
      </dl>
    </Card>
  );
}

function Using({ app }: { app: App }) {
  const api = useOperatorApi();
  const tenants = useInfiniteQuery({
    queryKey: operatorKeys.appTenants(app.slug),
    queryFn: ({ pageParam }) => api.appTenants(app.slug, pageParam),
    initialPageParam: "",
    getNextPageParam: (last) => last.next_cursor,
  });
  const list = tenants.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <section aria-label="Organisations using it" className="mt-8">
      <h2 className="mb-3 text-sm font-semibold text-fg">Organisations using it</h2>
      {tenants.isPending ? (
        <LoadingRows rows={2} />
      ) : tenants.isError && list.length === 0 ? (
        <ErrorState error={tenants.error} onRetry={() => void tenants.refetch()} />
      ) : list.length === 0 ? (
        <EmptyState icon={<Building2 />} title="No organisation has enabled it" />
      ) : (
        <>
          <Table>
            <THead>
              <tr>
                <Th>Tenant</Th>
                <Th>Status</Th>
              </tr>
            </THead>
            <tbody>
              {list.map((t) => (
                <Tr key={t.id}>
                  <Td className="py-2">
                    <Link to="/operator/tenants/$tenantId" params={{ tenantId: t.id }} className="font-medium text-accent hover:underline">
                      {t.name}
                    </Link>
                    <div className="font-mono text-xs text-fg-muted">{t.slug}</div>
                  </Td>
                  <Td>
                    <TenantStatus status={t.status} />
                  </Td>
                </Tr>
              ))}
            </tbody>
          </Table>
          {tenants.hasNextPage ? (
            <div className="mt-3 flex justify-center">
              <Button loading={tenants.isFetchingNextPage} onClick={() => void tenants.fetchNextPage()}>
                Load more
              </Button>
            </div>
          ) : null}
        </>
      )}
    </section>
  );
}

function RoleDialog({ app, perms, role, open, onClose }: { app: App; perms: PermissionDef[]; role: Role | null; open: boolean; onClose: () => void }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [chosen, setChosen] = useState<Set<string>>(new Set());
  const [error, setError] = useState("");
  const [seed, setSeed] = useState<string | null>(null);
  const key = open ? (role?.name ?? "") + "|" + String(open) : null;
  if (key !== seed) {
    setSeed(key);
    setName(role?.name ?? "");
    setDescription(role?.description ?? "");
    setChosen(new Set(role?.permissions ?? []));
    setError("");
  }
  const save = useMutation({
    mutationFn: () => {
      const body = { name: name.trim(), description: description.trim(), permissions: [...chosen].sort() };
      if (!role) return api.createRole(app.slug, body);
      return api.updateRole(app.slug, role.name, { ...(body.name !== role.name ? { name: body.name } : {}), description: body.description, permissions: body.permissions });
    },
    onSuccess: (r) => {
      void qc.invalidateQueries({ queryKey: keys.roles(app.slug) });
      toast.success(role ? `Role ${r.name} saved` : `Role ${r.name} created`);
      onClose();
    },
    onError: (e) => setError(errorText(e)),
  });
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={role ? `Edit ${role.name}` : `New role in ${app.name}`}
      description="Roles apply in every organisation using this app. Changes reach apps in the next token."
      className="w-[min(520px,calc(100vw-32px))]"
      onSubmit={() => {
        setError("");
        if (!name.trim()) return setError("Give the role a name.");
        save.mutate();
      }}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={save.isPending}>
            {role ? "Save" : "Create role"}
          </Button>
        </>
      }
    >
      <Field label="Name">{(id) => <Input id={id} value={name} onChange={(e) => setName(e.target.value)} autoFocus placeholder="e.g. reviewer" />}</Field>
      <Field label="Description">{(id) => <Input id={id} value={description} onChange={(e) => setDescription(e.target.value)} />}</Field>
      <fieldset>
        <legend className="mb-2 text-xs font-medium text-fg">Permissions</legend>
        {perms.length === 0 ? <p className="text-xs text-fg-muted">This app's manifest declares no permissions.</p> : null}
        <div className="flex max-h-64 flex-col gap-1 overflow-y-auto">
          {perms.map((p) => (
            <label key={p.name} className="flex cursor-pointer items-start gap-2.5 rounded-md px-2 py-1.5 hover:bg-bg-muted">
              <input
                type="checkbox"
                className="mt-0.5 accent-[var(--accent)]"
                checked={chosen.has(p.name)}
                onChange={(e) => {
                  const next = new Set(chosen);
                  if (e.target.checked) next.add(p.name);
                  else next.delete(p.name);
                  setChosen(next);
                }}
              />
              <span>
                <span className="font-mono text-xs text-fg">{p.name}</span>
                {p.description ? <span className="block text-xs text-fg-muted">{p.description}</span> : null}
              </span>
            </label>
          ))}
        </div>
      </fieldset>
      {error ? <p className="text-xs text-danger">{error}</p> : null}
    </Dialog>
  );
}

function Roles({ app }: { app: App }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  // the role being edited, or "new"; perms is the catalogue at the time it was opened
  const [editing, setEditing] = useState<{ role: Role | null; perms: PermissionDef[] } | null>(null);
  const [deleting, setDeleting] = useState<Role | null>(null);
  const del = useMutation({
    mutationFn: (r: Role) => api.deleteRole(app.slug, r.name),
    onSuccess: (_x, r) => {
      setDeleting(null);
      void qc.invalidateQueries({ queryKey: keys.roles(app.slug) });
      toast.success(`Role ${r.name} deleted`);
    },
    onError: (e) => {
      setDeleting(null);
      toast.error("Couldn't delete the role", errorText(e));
    },
  });
  return (
    <>
      <AppRoles
        app={app}
        toolbar={(perms) => (
          <Button size="sm" variant="primary" icon={<Plus className="size-3.5" />} onClick={() => setEditing({ role: null, perms })}>
            New role
          </Button>
        )}
        actions={(r, perms) => (
          <div className="flex gap-1">
            <Button size="sm" variant="ghost" onClick={() => setEditing({ role: r, perms })}>
              Edit
            </Button>
            <Button size="sm" variant="ghost" onClick={() => setDeleting(r)} disabled={r.is_default} title={r.is_default ? "The default role cannot be deleted" : undefined}>
              Delete
            </Button>
          </div>
        )}
      />
      <RoleDialog app={app} perms={editing?.perms ?? []} role={editing?.role ?? null} open={editing !== null} onClose={() => setEditing(null)} />
      <ConfirmDialog
        open={deleting !== null}
        onClose={() => setDeleting(null)}
        onConfirm={() => deleting && del.mutate(deleting)}
        loading={del.isPending}
        danger
        title={`Delete ${deleting?.name ?? ""}?`}
        description="A role someone holds cannot be deleted; revoke it from them first."
        confirmLabel="Delete"
      />
    </>
  );
}

export function AppAdminPage() {
  const slug = useParams({ strict: false, select: (p: { slug?: string }) => p.slug ?? "" });
  const apps = useApps();
  const [updating, setUpdating] = useState(false);
  return (
    <>
      <Link to="/operator/apps" className="mb-3 inline-flex items-center gap-1 text-[13px] text-fg-muted hover:text-fg">
        <ArrowLeft className="size-3.5" aria-hidden /> Apps
      </Link>
      <QueryView query={apps}>
        {(all) => {
          const app = all.find((a) => a.slug === slug);
          if (!app) return <NotFoundPage />;
          return (
            <div key={app.slug}>
              <PageHeader
                title={app.name}
                description="What it is, who uses it, and its roles, secrets and webhooks. They apply in every organisation using this app."
                actions={
                  <Button icon={<Upload className="size-3.5" />} onClick={() => setUpdating(true)}>
                    Update from manifest
                  </Button>
                }
              />
              <Record app={app} />
              <Using app={app} />
              <section aria-label="Roles and permissions" className="mt-8">
                <h2 className="mb-3 text-sm font-semibold text-fg">Roles</h2>
                <Roles app={app} />
              </section>
              <AppSecrets app={app} />
              <AppWebhooks app={app} />
              <ManifestDialog open={updating} app={app} onClose={() => setUpdating(false)} onApplied={() => {}} />
            </div>
          );
        }}
      </QueryView>
    </>
  );
}
