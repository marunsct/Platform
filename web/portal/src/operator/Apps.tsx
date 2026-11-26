// SPDX-License-Identifier: Apache-2.0
// The apps of the installation, and one app's roles: changes here apply in every organisation using the app.
import { useState } from "react";
import { Link, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AppWindow, ArrowLeft, Plus } from "lucide-react";
import { useApp } from "../app/context";
import { keys } from "../app/queries";
import { PageHeader, QueryView, errorText } from "../app/states";
import type { App, PermissionDef, Role } from "../lib/types";
import { AppRoles } from "../pages/Roles";
import { NotFoundPage } from "../pages/NotFound";
import { Badge, Button, ConfirmDialog, Dialog, EmptyState, Field, Input, Table, Td, Th, THead, Tr, useToast } from "../ui";
import { useOperatorApi } from "./api";

function useApps() {
  const { ep } = useApp();
  return useQuery({ queryKey: keys.apps, queryFn: ep.apps });
}

export function AppsAdminPage() {
  const apps = useApps();
  return (
    <>
      <PageHeader title="Apps" description="The apps registered in this installation. Open one to change its roles." />
      <QueryView query={apps}>
        {(all) =>
          all.length === 0 ? (
            <EmptyState icon={<AppWindow />} title="No apps registered">
              Register an app from its manifest with <span className="font-mono">PUT /admin/v1/apps/&#123;slug&#125;</span>.
            </EmptyState>
          ) : (
            <Table>
              <THead>
                <tr>
                  <Th>App</Th>
                  <Th>Status</Th>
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
                  </Tr>
                ))}
              </tbody>
            </Table>
          )
        }
      </QueryView>
    </>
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
            <>
              <PageHeader title={app.name} description="Its roles and the permissions they grant. They apply in every organisation using this app." />
              <Roles key={app.slug} app={app} />
            </>
          );
        }}
      </QueryView>
    </>
  );
}
