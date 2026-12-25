// SPDX-License-Identifier: Apache-2.0
// The engines the installation's operators registered for apps' bindings: Postgres servers and Valkey (or Redis 7+)
// instances (technical specification §7.9). Matura does not run them.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Database, Ellipsis, Plus } from "lucide-react";
import { useApp } from "../app/context";
import { PageHeader, QueryView, errorText } from "../app/states";
import { optimisticList } from "../app/optimistic";
import { Button, Checkbox, ConfirmDialog, DataTable, EmptyState, Field, FormDialog, Input, Menu, MenuItem, Select, StatusBadge, useToast } from "../ui";
import { auditChanged, operatorKeys } from "./api";

export interface Instance {
  id: string;
  kind: "postgres" | "valkey";
  name: string;
  host: string;
  port: number;
  admin_user: string;
  sslmode: string;
  region: string;
  dedicated: boolean;
  status: "active" | "draining" | "disabled";
}

interface InstanceCheck {
  ok: boolean;
  provider?: string;
  server_version?: string;
  cluster?: boolean;
  error?: string;
}

export const instanceKeys = operatorKeys.serviceInstances;
const path = (id?: string) => `/admin/v1/service-instances${id ? `/${encodeURIComponent(id)}` : ""}`;

export function useInstances() {
  const { ep } = useApp();
  return useQuery({ queryKey: instanceKeys, queryFn: () => ep.client.get<{ items: Instance[] }>(path()).then((r) => r.items) });
}

const TLS = { postgres: ["require", "verify-full", "verify-ca", "prefer", "disable"], valkey: ["verify-full", "require", "disable"] };

function RegisterDialog({ onClose }: { onClose: () => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [form, setForm] = useState({ kind: "valkey" as Instance["kind"], name: "", host: "", port: "", admin_user: "", admin_password: "", sslmode: "verify-full", region: "", dedicated: false });
  const set = (patch: Partial<typeof form>) => setForm((f) => ({ ...f, ...patch }));
  const save = useMutation({
    mutationFn: () => {
      const { port, ...rest } = form;
      return ep.client.post<Instance>(path(), { ...rest, ...(port ? { port: Number(port) } : {}) });
    },
    onSuccess: (i) => {
      void qc.invalidateQueries({ queryKey: instanceKeys });
      void auditChanged(qc);
      toast.success(`${i.name} registered`, "Test it to see whether apps can use it.");
      onClose();
    },
  });
  const ready = !!(form.name && form.host && form.admin_user && form.admin_password) && /^\d*$/.test(form.port);
  const text = (key: "name" | "host" | "port" | "admin_user" | "admin_password" | "region", label: string, hint?: string, type = "text") => (
    <Field label={label} hint={hint}>
      {(id) => <Input id={id} type={type} value={form[key]} onChange={(e) => set({ [key]: e.target.value })} autoComplete="off" spellCheck={false} />}
    </Field>
  );
  return (
    <FormDialog
      open
      onClose={onClose}
      title="Register an instance"
      description="An engine you run. The admin password is stored encrypted and never shown again."
      size="lg"
      submitLabel="Register"
      loading={save.isPending}
      disabled={!ready}
      onSubmit={() => save.mutate()}
      error={save.error ? errorText(save.error) : undefined}
    >
      <fieldset className="flex min-w-0 flex-col gap-4">
        <legend className="mb-3 text-heading text-fg">Connection</legend>
        <Field label="Kind">
          {(id) => (
            <Select
              id={id}
              value={form.kind}
              onChange={(e) => {
                const kind = e.target.value as Instance["kind"];
                set({ kind, sslmode: TLS[kind][0]! });
              }}
            >
              <option value="valkey">Valkey or Redis 7+</option>
              <option value="postgres">Postgres</option>
            </Select>
          )}
        </Field>
        {text("name", "Name", "Lower-case letters, digits or hyphens.")}
        {text("host", "Host", "As both maturad and the apps reach it.")}
        {text("port", "Port", `Empty for ${form.kind === "postgres" ? 5432 : 6379}.`)}
        <Field label="TLS">
          {(id) => (
            <Select id={id} value={form.sslmode} onChange={(e) => set({ sslmode: e.target.value })}>
              {TLS[form.kind].map((m) => (
                <option key={m} value={m}>
                  {m}
                </option>
              ))}
            </Select>
          )}
        </Field>
        {text("region", "Region", "Optional. A label for you: Matura does not choose or refuse a server by it.")}
        <Checkbox label="Dedicated: used only by organisations an operator assigns to it" checked={form.dedicated} onChange={(e) => set({ dedicated: e.target.checked })} />
      </fieldset>
      <fieldset className="flex min-w-0 flex-col gap-4">
        <legend className="mb-3 text-heading text-fg">Credentials</legend>
        {text("admin_user", "Admin user")}
        {text("admin_password", "Admin password", undefined, "password")}
      </fieldset>
    </FormDialog>
  );
}

/** How the last test of an instance on this page went. */
type Outcome = { result?: InstanceCheck; error?: unknown };

function RowButtons({ i, onTested, onStatus, onRemove }: { i: Instance; onTested: (o: Outcome) => void; onStatus: (to: Instance["status"]) => void; onRemove: () => void }) {
  const { ep } = useApp();
  const test = useMutation({
    mutationFn: () => ep.client.post<InstanceCheck>(`${path(i.id)}/test`),
    onMutate: () => onTested({}),
    onSuccess: (result) => onTested({ result }),
    onError: (error) => onTested({ error }),
  });
  const toggle = i.status === "active" ? "Drain" : "Activate";
  const flip = () => onStatus(i.status === "active" ? "draining" : "active");
  return (
    <div className="flex items-center justify-end gap-1">
      <Button size="sm" variant="ghost" loading={test.isPending} onClick={() => test.mutate()}>
        Test
      </Button>
      {/* on a phone the other two are in a menu */}
      <Button size="sm" variant="ghost" className="max-sm:hidden" onClick={flip}>
        {toggle}
      </Button>
      <Button size="sm" variant="danger-ghost" className="max-sm:hidden" onClick={onRemove}>
        Remove
      </Button>
      <Menu
        align="end"
        className="sm:hidden"
        trigger={({ open, toggle: openMenu }) => (
          <Button
            size="sm"
            variant="ghost"
            className="px-1.5"
            aria-label={`More actions for ${i.name}`}
            aria-haspopup="menu"
            aria-expanded={open}
            onClick={openMenu}
            icon={<Ellipsis aria-hidden className="size-4" />}
          />
        )}
      >
        {(close) => (
          <>
            <MenuItem
              onSelect={() => {
                close();
                flip();
              }}
            >
              {toggle}
            </MenuItem>
            <MenuItem
              danger
              onSelect={() => {
                close();
                onRemove();
              }}
            >
              Remove
            </MenuItem>
          </>
        )}
      </Menu>
    </div>
  );
}

function TestResult({ outcome }: { outcome: Outcome | undefined }) {
  const result = outcome?.result;
  if (result) {
    return (
      <div role="status" className={`mt-1 max-w-md text-small font-normal break-words ${result.ok ? "text-success" : "text-danger"}`}>
        {result.ok ? `Usable: ${result.provider} ${result.server_version}${result.cluster ? ", cluster" : ""}` : result.error}
      </div>
    );
  }
  return outcome?.error ? (
    <div role="alert" className="mt-1 text-small font-normal text-danger">
      {errorText(outcome.error)}
    </div>
  ) : null;
}

export function ServicesPage() {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const instances = useInstances();
  const [registering, setRegistering] = useState(false);
  const [removing, setRemoving] = useState<Instance | null>(null);
  const [tests, setTests] = useState<Record<string, Outcome>>({});
  const refresh = () => Promise.all([qc.invalidateQueries({ queryKey: instanceKeys }), auditChanged(qc)]);
  const status = useMutation({
    mutationFn: ({ i, to }: { i: Instance; to: Instance["status"] }) => ep.client.request<Instance>("PATCH", path(i.id), { body: { status: to } }),
    onMutate: ({ i, to }) => optimisticList<Instance>(qc, instanceKeys, { update: (x) => (x.id === i.id ? { ...x, status: to } : x) }),
    onError: (e, { i }, rollback) => {
      rollback?.();
      toast.error(`Couldn't change ${i.name}`, errorText(e));
    },
    onSettled: () => void refresh(),
  });
  const remove = useMutation({
    mutationFn: (i: Instance) => ep.client.del(path(i.id)),
    onSuccess: (_r, i) => {
      toast.success(`${i.name} removed`);
      void refresh();
    },
    onError: (e, i) => toast.error(`Couldn't remove ${i.name}`, errorText(e)),
    onSettled: () => setRemoving(null),
  });
  return (
    <>
      <PageHeader
        title="Services"
        description="The Postgres servers and Valkey instances that apps' data, caches and queues are placed on. A draining one takes no new bindings."
        actions={
          <Button variant="primary" icon={<Plus className="size-3.5" />} onClick={() => setRegistering(true)}>
            Register instance
          </Button>
        }
      />
      <QueryView query={instances}>
        {(list) => (
          <DataTable
            label="Instances"
            rows={list}
            rowKey={(i) => i.id}
            empty={
              <EmptyState icon={<Database />} title="No instances">
                Bindings that Matura manages wait until an instance of their kind is registered.
              </EmptyState>
            }
            columns={[
              {
                id: "instance",
                header: "Instance",
                priority: 1,
                cell: (i) => (
                  <div className="py-1">
                    <div className="font-medium text-fg">{i.name}</div>
                    <div className="text-caption font-normal text-fg-muted">
                      {i.kind}
                      {i.dedicated ? ", dedicated" : ""}
                      {i.region ? `, ${i.region}` : ""}
                    </div>
                    <TestResult outcome={tests[i.id]} />
                  </div>
                ),
              },
              { id: "address", header: "Address", className: "font-mono text-small break-all text-fg-muted", cell: (i) => `${i.host}:${i.port} (${i.sslmode})` },
              { id: "status", header: "Status", cell: (i) => <StatusBadge kind="instance" status={i.status} /> },
              {
                id: "actions",
                header: <span className="sr-only">Actions</span>,
                align: "right",
                className: "whitespace-nowrap",
                cell: (i) => (
                  <RowButtons i={i} onTested={(o) => setTests((t) => ({ ...t, [i.id]: o }))} onStatus={(to) => status.mutate({ i, to })} onRemove={() => setRemoving(i)} />
                ),
              },
            ]}
          />
        )}
      </QueryView>
      <ConfirmDialog
        open={removing !== null}
        onClose={() => setRemoving(null)}
        onConfirm={() => removing && remove.mutate(removing)}
        loading={remove.isPending}
        danger
        title={`Remove ${removing?.name ?? ""}?`}
        description="Matura forgets the instance and its admin password. This is refused while bindings use it: drain it first."
        confirmLabel="Remove"
      />
      {registering ? <RegisterDialog onClose={() => setRegistering(false)} /> : null}
    </>
  );
}
