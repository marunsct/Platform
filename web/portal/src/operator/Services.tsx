// SPDX-License-Identifier: Apache-2.0
// The engines the installation's operators registered for apps' bindings: Postgres servers and Valkey (or Redis 7+)
// instances (technical specification §7.9). Matura does not run them.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Database, Plus } from "lucide-react";
import { useApp } from "../app/context";
import { PageHeader, QueryView, errorText } from "../app/states";
import { Badge, Button, ConfirmDialog, Dialog, EmptyState, Field, Input, Select, Table, Td, Th, THead, Tr, useToast } from "../ui";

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

export const instanceKeys = ["operator", "service-instances"] as const;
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
    <Dialog
      open
      onClose={onClose}
      title="Register an instance"
      description="An engine you run. The admin password is stored encrypted and never shown again."
      className="w-[min(520px,calc(100vw-32px))]"
      onSubmit={() => ready && save.mutate()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={save.isPending} disabled={!ready}>
            Register
          </Button>
        </>
      }
    >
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
      {text("admin_user", "Admin user")}
      {text("admin_password", "Admin password", undefined, "password")}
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
      {text("region", "Region", "Optional.")}
      <label className="flex items-center gap-2 text-[13px] text-fg">
        <input type="checkbox" checked={form.dedicated} onChange={(e) => set({ dedicated: e.target.checked })} />
        Dedicated: used only by tenants an operator assigns to it
      </label>
      {save.error ? (
        <p role="alert" className="text-xs text-danger">
          {errorText(save.error)}
        </p>
      ) : null}
    </Dialog>
  );
}

function InstanceRow({ i }: { i: Instance }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [removing, setRemoving] = useState(false);
  const refresh = () => qc.invalidateQueries({ queryKey: instanceKeys });
  const test = useMutation({ mutationFn: () => ep.client.post<InstanceCheck>(`${path(i.id)}/test`) });
  const status = useMutation({
    mutationFn: (to: Instance["status"]) => ep.client.request<Instance>("PATCH", path(i.id), { body: { status: to } }),
    onSuccess: () => void refresh(),
    onError: (e) => toast.error(`Couldn't change ${i.name}`, errorText(e)),
  });
  const remove = useMutation({
    mutationFn: () => ep.client.del(path(i.id)),
    onSuccess: () => {
      toast.success(`${i.name} removed`);
      void refresh();
    },
    onError: (e) => toast.error(`Couldn't remove ${i.name}`, errorText(e)),
    onSettled: () => setRemoving(false),
  });
  const result = test.data;
  return (
    <Tr>
      <Td>
        <div className="font-medium text-fg">{i.name}</div>
        <div className="text-xs text-fg-muted">
          {i.kind}
          {i.dedicated ? ", dedicated" : ""}
          {i.region ? `, ${i.region}` : ""}
        </div>
        {result ? (
          <div role="status" className={`mt-1 max-w-md text-xs break-words ${result.ok ? "text-success" : "text-danger"}`}>
            {result.ok ? `Usable: ${result.provider} ${result.server_version}${result.cluster ? ", cluster" : ""}` : result.error}
          </div>
        ) : test.error ? (
          <div role="alert" className="mt-1 text-xs text-danger">
            {errorText(test.error)}
          </div>
        ) : null}
      </Td>
      <Td className="hidden font-mono text-xs text-fg-muted md:table-cell">
        {i.host}:{i.port} ({i.sslmode})
      </Td>
      <Td>
        <Badge tone={i.status === "active" ? "success" : "warning"}>{i.status}</Badge>
      </Td>
      <Td className="text-right whitespace-nowrap">
        <Button size="sm" variant="ghost" loading={test.isPending} onClick={() => test.mutate()}>
          Test
        </Button>
        <Button size="sm" variant="ghost" loading={status.isPending} onClick={() => status.mutate(i.status === "active" ? "draining" : "active")}>
          {i.status === "active" ? "Drain" : "Activate"}
        </Button>
        <Button size="sm" variant="ghost" onClick={() => setRemoving(true)}>
          Remove
        </Button>
        <ConfirmDialog
          open={removing}
          onClose={() => setRemoving(false)}
          onConfirm={() => remove.mutate()}
          loading={remove.isPending}
          danger
          title={`Remove ${i.name}?`}
          description="Matura forgets the instance and its admin password. This is refused while bindings use it: drain it first."
          confirmLabel="Remove"
        />
      </Td>
    </Tr>
  );
}

export function ServicesPage() {
  const instances = useInstances();
  const [registering, setRegistering] = useState(false);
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
        {(list) =>
          list.length === 0 ? (
            <EmptyState icon={<Database />} title="No instances">
              Bindings that Matura manages wait until an instance of their kind is registered.
            </EmptyState>
          ) : (
            <Table>
              <THead>
                <tr>
                  <Th>Instance</Th>
                  <Th className="hidden md:table-cell">Address</Th>
                  <Th>Status</Th>
                  <Th aria-label="Actions" />
                </tr>
              </THead>
              <tbody>
                {list.map((i) => (
                  <InstanceRow key={i.id} i={i} />
                ))}
              </tbody>
            </Table>
          )
        }
      </QueryView>
      {registering ? <RegisterDialog onClose={() => setRegistering(false)} /> : null}
    </>
  );
}
