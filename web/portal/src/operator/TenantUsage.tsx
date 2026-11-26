// SPDX-License-Identifier: Apache-2.0
// What a tenant may use and uses, and where its data is.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Database } from "lucide-react";
import { useApp } from "../app/context";
import { keys } from "../app/queries";
import { QueryView, errorText } from "../app/states";
import { UsageTable } from "../app/UsageTable";
import { bindingKeys, bindingPlace, bindingTone, bindingsPath, type Binding } from "../lib/bindings";
import { Badge, Button, Dialog, EmptyState, Field, Select, Table, Td, Th, THead, Tr, useToast } from "../ui";
import { operatorKeys, useOperatorApi } from "./api";
import { useInstances } from "./Services";
import { ChangePlan } from "./TenantPlan";

export function TenantUsage({ tid, editable }: { tid: string; editable: boolean }) {
  const api = useOperatorApi();
  const entitlements = useQuery({ queryKey: operatorKeys.entitlements(tid), queryFn: () => api.entitlements(tid) });
  return (
    <section aria-label="Usage and limits" className="mt-8">
      <h2 className="mb-3 text-sm font-semibold text-fg">Usage and limits</h2>
      <QueryView query={entitlements} rows={3}>
        {(e) => (
          <>
            <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
              <p className="text-[13px] text-fg-muted">
                Plan: {e.plan ? e.plan.name || e.plan.id : "none"}
                {e.overrides && Object.keys(e.overrides).length ? ", with limits of its own for this tenant" : ""}
              </p>
              {editable ? <ChangePlan tid={tid} current={e} /> : null}
            </div>
            <UsageTable entitlements={e} />
          </>
        )}
      </QueryView>
    </section>
  );
}

function AssignDialog({ tid, binding, app, onClose }: { tid: string; binding: Binding; app: string; onClose: () => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const instances = useInstances();
  const [chosen, setChosen] = useState("");
  const assign = useMutation({
    mutationFn: () =>
      ep.client.put(`/admin/v1/tenants/${encodeURIComponent(tid)}/apps/${encodeURIComponent(app)}/bindings/${encodeURIComponent(binding.service)}/instance`, { instance_id: chosen }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: bindingKeys.tenant(tid) });
      toast.success("Instance assigned", `${app}, service ${binding.service}`);
      onClose();
    },
  });
  const choices = (instances.data ?? []).filter((i) => i.kind === binding.kind && i.dedicated && i.status === "active");
  return (
    <Dialog
      open
      onClose={onClose}
      title={`Assign an instance to ${app}, service ${binding.service}`}
      description="The tenant's data is then created on that instance. It cannot be moved afterwards."
      onSubmit={() => chosen && assign.mutate()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={assign.isPending} disabled={!chosen}>
            Assign
          </Button>
        </>
      }
    >
      <Field label="Dedicated instance" hint={instances.isSuccess && choices.length === 0 ? `Register an active dedicated ${binding.kind} instance first.` : undefined}>
        {(id) => (
          <Select id={id} value={chosen} onChange={(e) => setChosen(e.target.value)} autoFocus>
            <option value="">Choose an instance…</option>
            {choices.map((i) => (
              <option key={i.id} value={i.id}>
                {i.name}
              </option>
            ))}
          </Select>
        )}
      </Field>
      {assign.error ? (
        <p role="alert" className="text-xs text-danger">
          {errorText(assign.error)}
        </p>
      ) : null}
    </Dialog>
  );
}

/** The tenant's bindings of every app and service; a dedicated one without an instance waits for the operator. */
export function TenantPlacements({ tid }: { tid: string }) {
  const { ep } = useApp();
  const bindings = useQuery({ queryKey: bindingKeys.tenant(tid), queryFn: () => ep.client.get<{ items: Binding[] }>(bindingsPath(tid)).then((r) => r.items) });
  const apps = useQuery({ queryKey: keys.apps, queryFn: ep.apps });
  const appSlug = (id: string) => apps.data?.find((a) => a.id === id)?.slug;
  const appName = (id: string) => appSlug(id) ?? id.slice(0, 8);
  const [assigning, setAssigning] = useState<Binding | null>(null);
  return (
    <section aria-label="Data placements" className="mt-8">
      <h2 className="mb-3 text-sm font-semibold text-fg">Data placements</h2>
      <QueryView query={bindings} rows={2}>
        {(list) =>
          list.length === 0 ? (
            <EmptyState icon={<Database />} title="No data placements">
              An app gets one for each of its services when the tenant enables it.
            </EmptyState>
          ) : (
            <Table>
              <THead>
                <tr>
                  <Th>App and service</Th>
                  <Th>State</Th>
                  <Th>Mode</Th>
                  <Th className="hidden sm:table-cell">Where</Th>
                </tr>
              </THead>
              <tbody>
                {list.map((b) => (
                  <Tr key={b.id}>
                    <Td>
                      <div className="font-medium text-fg">{appName(b.app_id)}</div>
                      <div className="text-xs text-fg-muted">
                        {b.service} ({b.kind})
                      </div>
                    </Td>
                    <Td>
                      <Badge tone={bindingTone(b.state)}>{b.state}</Badge>
                      {b.error ? <div className="max-w-xs text-xs break-words text-danger">{b.error}</div> : null}
                      {b.drift ? <div className="max-w-xs text-xs break-words text-warning">Drift: {b.drift}</div> : null}
                      {b.dedicated && b.manager === "platform" && !b.instance_id && appSlug(b.app_id) && (b.state === "requested" || b.state === "failed") ? (
                        <div className="mt-1">
                          <Button size="sm" onClick={() => setAssigning(b)}>
                            Assign instance
                          </Button>
                        </div>
                      ) : null}
                    </Td>
                    <Td className="text-fg-muted">
                      {b.mode}, managed by the {b.manager}
                    </Td>
                    <Td className="hidden font-mono text-xs break-all text-fg-muted sm:table-cell">{bindingPlace(b)}</Td>
                  </Tr>
                ))}
              </tbody>
            </Table>
          )
        }
      </QueryView>
      {assigning ? <AssignDialog tid={tid} binding={assigning} app={appSlug(assigning.app_id)!} onClose={() => setAssigning(null)} /> : null}
    </section>
  );
}
