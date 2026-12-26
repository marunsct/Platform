// SPDX-License-Identifier: Apache-2.0
// The apps of the installation, and one app: its manifest, the organisations using it, roles, secrets and webhooks.
// Changes here apply in every organisation using the app.
import { AppIcon } from "../app/Launcher";
import { lazy, Suspense, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AppWindow, ArrowLeft, Building2, Plus, Upload } from "lucide-react";
import { useApp } from "../app/context";
import { useCommand } from "../app/commands";
import { keys, queries } from "../app/queries";
import { LoadingRows, PageHeader, QueryView, ErrorState, errorText } from "../app/states";
import type { App, PermissionDef, Role } from "../lib/types";
import { AppRoles } from "../pages/Roles";
import { NotFoundPage } from "../pages/NotFound";
import { DOOR_ONLY, profileWords } from "../lib/integration";
import { Badge, Button, Card, Checkbox, ConfirmDialog, DataTable, DescriptionList, EmptyState, Field, FormDialog, InfiniteList, Input, Seal, Section, StatusBadge, TableSkeleton, useToast, type Column, type Description } from "../ui";
import { auditChanged, operatorKeys, useOperatorApi, type TenantSummary } from "./api";
import { ManifestDialog } from "./AppManifest";
import { AppSecrets } from "./AppSecrets";
import { AppWebhooks } from "./AppWebhooks";

// the data lifecycle (level, map, login, runs) is a chunk of its own, loaded when an app opens
const AppDataLifecycle = lazy(() => import("./AppDataLifecycle"));

function useApps() {
  const { ep } = useApp();
  return useQuery(queries.apps(ep));
}

export function AppsAdminPage() {
  const api = useOperatorApi();
  const apps = useApps();
  const stats = useQuery({ queryKey: operatorKeys.stats, queryFn: api.stats });
  const navigate = useNavigate();
  const [registering, setRegistering] = useState(false);
  useCommand({ id: "app.register", label: "Register app", run: () => setRegistering(true) });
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
        {(all) => (
          <DataTable
            label="Apps"
            rows={all}
            rowKey={(a) => a.slug}
            empty={
              <EmptyState icon={<AppWindow />} title="No apps registered" action={<Button onClick={() => setRegistering(true)}>Register your first app</Button>}>
                Register an app from its manifest, here or with <span className="font-mono">matura app apply</span>.
              </EmptyState>
            }
            columns={[
              {
                id: "app",
                header: "App",
                priority: 1,
                cell: (a) => (
                  <div className="py-1">
                    <Link to="/operator/apps/$slug" params={{ slug: a.slug }} className="font-medium text-accent-text hover:underline">
                      {a.name}
                    </Link>
                    <div className="font-mono text-caption font-normal text-fg-muted">{a.slug}</div>
                  </div>
                ),
              },
              { id: "status", header: "Status", cell: (a) => <StatusBadge kind="app" status={a.status} /> },
              { id: "tenants", header: "Organisations using it", align: "right", className: "tabular-nums", cell: (a) => using.get(a.slug) ?? "—" },
            ]}
          />
        )}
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

/** The profile the app declares and what it guarantees, in the operator's words; "protected at the door only" is said, not implied. */
function Integration({ app }: { app: App }) {
  const profile = app.manifest.integration?.profile;
  if (!profile || !profileWords[profile]) return <>not declared</>;
  const w = profileWords[profile];
  return (
    <span className="flex flex-col gap-0.5">
      <span>
        <Badge tone={w.doorOnly ? "warning" : "neutral"}>{w.label}</Badge>
      </span>
      <span>{w.line}</span>
      {w.doorOnly ? <span>{DOOR_ONLY}</span> : null}
    </span>
  );
}

function Record({ app }: { app: App }) {
  const rows: Description[] = [
    { label: "Address name", value: app.slug, mono: true, copy: app.slug },
    { label: "Client id", value: app.client_id, mono: true, copy: app.client_id },
    { label: "Suggested role", value: app.manifest.default_role || "none" },
    { label: "Role of owners", value: app.manifest.owner_role || "none" },
    { label: "Databases", value: databases(app) },
    { label: "Integration", value: <Integration app={app} /> },
    { label: "Webhook address", value: app.manifest.events?.webhook_url ? <span className="font-mono text-small break-all">{app.manifest.events.webhook_url}</span> : "none in the manifest" },
    // how the launcher opens it (access features §3); placeholders as written, filled in per organisation
    {
      label: "Launch address",
      value: app.manifest.launch?.url ? <span className="font-mono text-small break-all">{app.manifest.launch.url}</span> : "none: members cannot open it from the portal",
    },
    { label: "Description", value: app.manifest.launch?.description || "none" },
    { label: "Icon", value: <AppIcon item={{ app: app.slug, name: app.name, icon: app.manifest.launch?.icon }} /> },
  ];
  return (
    <Card>
      <DescriptionList items={rows} />
    </Card>
  );
}

const tenantColumns: Column<TenantSummary>[] = [
  {
    id: "tenant",
    header: "Organisation",
    priority: 1,
    cell: (t) => (
      <span className="flex items-center gap-2.5 py-1">
        <Seal name={t.name} id={t.id} />
        <span className="min-w-0">
          <Link to="/operator/tenants/$tenantId" params={{ tenantId: t.id }} className="font-medium text-accent-text hover:underline">
            {t.name}
          </Link>
          <span className="block font-mono text-caption font-normal text-fg-muted">{t.slug}</span>
        </span>
      </span>
    ),
  },
  { id: "status", header: "Status", cell: (t) => <StatusBadge kind="tenant" status={t.status} /> },
];

function Using({ slug }: { slug: string }) {
  const api = useOperatorApi();
  const tenants = useInfiniteQuery({
    queryKey: operatorKeys.appTenants(slug),
    queryFn: ({ pageParam }) => api.appTenants(slug, pageParam),
    initialPageParam: "",
    getNextPageParam: (last) => last.next_cursor,
  });
  return (
    <Section title="Organisations using it" label="Organisations using it">
      <InfiniteList
        query={tenants}
        items={(d) => d.pages.flatMap((p) => p.items)}
        skeleton={<TableSkeleton columns={tenantColumns.map((c) => c.header)} rows={2} />}
        renderError={(error, retry) => <ErrorState error={error} onRetry={retry} />}
        empty={<EmptyState icon={<Building2 />} title="No organisation has enabled it" />}
      >
        {(list) => <DataTable label="Organisations using it" columns={tenantColumns} rows={list} rowKey={(t) => t.id} />}
      </InfiniteList>
    </Section>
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
      void auditChanged(qc);
      toast.success(role ? `Role ${r.name} saved` : `Role ${r.name} created`);
      onClose();
    },
    onError: (e) => setError(errorText(e)),
  });
  return (
    <FormDialog
      open={open}
      onClose={onClose}
      title={role ? `Edit ${role.name}` : `New role in ${app.name}`}
      description="Roles apply in every organisation using this app. Changes reach apps in the next token."
      size="lg"
      submitLabel={role ? "Save" : "Create role"}
      loading={save.isPending}
      onSubmit={() => {
        setError("");
        if (!name.trim()) return setError("Give the role a name.");
        save.mutate();
      }}
      error={error || undefined}
      fields={{ name: /give the role a name/i }}
    >
      {(errors) => (
        <>
          <Field label="Name" error={errors.name}>
            {(id) => <Input id={id} value={name} onChange={(e) => setName(e.target.value)} autoFocus placeholder="e.g. reviewer" />}
          </Field>
          <Field label="Description">{(id) => <Input id={id} value={description} onChange={(e) => setDescription(e.target.value)} />}</Field>
          <fieldset className="min-w-0">
            <legend className="mb-2 text-small font-medium text-fg">Permissions</legend>
            {perms.length === 0 ? <p className="text-small text-fg-muted">This app's manifest declares no permissions.</p> : null}
            <div className="flex max-h-64 flex-col gap-1 overflow-y-auto">
              {perms.map((p) => (
                <Checkbox
                  key={p.name}
                  className="rounded-sm px-2 py-1.5 hover:bg-bg-muted"
                  label={<span className="font-mono text-small">{p.name}</span>}
                  description={p.description}
                  checked={chosen.has(p.name)}
                  onChange={(e) => {
                    const next = new Set(chosen);
                    if (e.target.checked) next.add(p.name);
                    else next.delete(p.name);
                    setChosen(next);
                  }}
                />
              ))}
            </div>
          </fieldset>
        </>
      )}
    </FormDialog>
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
      void auditChanged(qc);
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
            <Button size="sm" variant="danger-ghost" aria-label={`Delete ${r.name}`} onClick={() => setDeleting(r)} disabled={r.is_default} title={r.is_default ? "The default role cannot be deleted" : undefined}>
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
  const app = apps.data?.find((a) => a.slug === slug);
  // there is no request for one app: it is looked up in the list, which may just be catching up with a registration
  if (apps.data && !app && !apps.isFetching) return <NotFoundPage />;
  const name = app?.name ?? slug;
  return (
    <>
      <Link to="/operator/apps" className="mb-3 inline-flex items-center gap-1 text-body text-fg-muted hover:text-fg">
        <ArrowLeft className="size-3.5" aria-hidden /> Apps
      </Link>
      {app ? (
        <PageHeader
          title={app.name}
          description="What it is, who uses it, and its roles, secrets and webhooks. They apply in every organisation using this app."
          actions={
            <Button icon={<Upload className="size-3.5" />} onClick={() => setUpdating(true)}>
              Update from manifest
            </Button>
          }
        />
      ) : apps.isError ? null : (
        <PageHeader title="" loading />
      )}
      {apps.isError && !apps.data ? (
        <QueryView query={apps}>{() => null}</QueryView>
      ) : (
        // the sections ask for what is theirs by the address name, without waiting for the list
        <div key={slug} className="flex flex-col gap-8">
          {app ? <Record app={app} /> : <LoadingRows />}
          <Using slug={slug} />
          <Suspense fallback={<LoadingRows rows={3} />}>
            <AppDataLifecycle slug={slug} />
          </Suspense>
          <Section title="Roles" label="Roles and permissions">
            {app ? <Roles app={app} /> : <LoadingRows rows={2} />}
          </Section>
          <AppSecrets slug={slug} name={name} />
          <AppWebhooks slug={slug} name={name} />
          {app ? <ManifestDialog open={updating} app={app} onClose={() => setUpdating(false)} onApplied={() => {}} /> : null}
        </div>
      )}
    </>
  );
}
