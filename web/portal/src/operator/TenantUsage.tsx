// SPDX-License-Identifier: Apache-2.0
// What a tenant may use and uses, and where its data is.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Database } from "lucide-react";
import { useApp } from "../app/context";
import { queries } from "../app/queries";
import { QueryView, errorText } from "../app/states";
import { UsageTable } from "../app/UsageTable";
import { bindingKeys, bindingPlace, waitingWho, type Binding } from "../lib/bindings";
import { Button, DataTable, EmptyState, Field, FormDialog, Section, Select, StatusBadge, useToast } from "../ui";
import { auditChanged, operatorKeys, useOperatorApi } from "./api";
import { useInstances } from "./Services";
import { ChangePlan } from "./TenantPlan";

export function TenantUsage({ tid, editable }: { tid: string; editable: boolean }) {
  const api = useOperatorApi();
  const entitlements = useQuery({ queryKey: operatorKeys.entitlements(tid), queryFn: () => api.entitlements(tid) });
  return (
    <Section title="Usage and limits" label="Usage and limits">
      <QueryView query={entitlements} rows={3}>
        {(e) => (
          <>
            <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
              <p className="text-body text-fg-muted">
                Plan: {e.plan ? e.plan.name || e.plan.id : "none"}
                {e.overrides && Object.keys(e.overrides).length ? ", with limits of its own for this organisation" : ""}
              </p>
              {editable ? <ChangePlan tid={tid} current={e} /> : null}
            </div>
            <UsageTable entitlements={e} />
          </>
        )}
      </QueryView>
    </Section>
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
      void auditChanged(qc);
      toast.success("Instance assigned", `${app}, service ${binding.service}`);
      onClose();
    },
  });
  const choices = (instances.data ?? []).filter((i) => i.kind === binding.kind && i.dedicated && i.status === "active");
  return (
    <FormDialog
      open
      onClose={onClose}
      title={`Assign an instance to ${app}, service ${binding.service}`}
      description="The organisation's data is then created on that instance. It cannot be moved afterwards."
      submitLabel="Assign"
      loading={assign.isPending}
      disabled={!chosen}
      onSubmit={() => assign.mutate()}
      error={assign.error ? errorText(assign.error) : undefined}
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
    </FormDialog>
  );
}

/** The tenant's bindings of every app and service; a dedicated one without an instance waits for the operator. */
export function TenantPlacements({ tid }: { tid: string }) {
  const { ep } = useApp();
  const bindings = useQuery(queries.bindings(ep, tid));
  const apps = useQuery(queries.apps(ep));
  const appSlug = (id: string) => apps.data?.find((a) => a.id === id)?.slug;
  const appName = (id: string) => appSlug(id) ?? id.slice(0, 8);
  const [assigning, setAssigning] = useState<Binding | null>(null);
  return (
    <Section title="Data placements" label="Data placements">
      <QueryView query={bindings} rows={2}>
        {(list) => (
          <DataTable
            label="Data placements"
            rows={list}
            rowKey={(b) => b.id}
            empty={
              <EmptyState icon={<Database />} title="No data placements">
                An app gets one for each of its services when the organisation enables it.
              </EmptyState>
            }
            columns={[
              {
                id: "app",
                header: "App and service",
                priority: 1,
                cell: (b) => (
                  <div className="py-1">
                    <div className="font-medium text-fg">{appName(b.app_id)}</div>
                    <div className="text-caption font-normal text-fg-muted">
                      {b.service} ({b.kind})
                    </div>
                  </div>
                ),
              },
              {
                id: "state",
                header: "State",
                cell: (b) => (
                  <div className="min-w-0 py-1">
                    <StatusBadge kind="binding" status={b.state} />
                    {b.waiting ? (
                      <div className="max-w-xs text-small break-words text-fg-muted">
                        Waiting for {waitingWho(b)}: {b.waiting}
                      </div>
                    ) : null}
                    {b.error ? <div className="max-w-xs text-small break-words text-danger">{b.error}</div> : null}
                    {b.drift ? <div className="max-w-xs text-small break-words text-warning">Drift: {b.drift}</div> : null}
                    {b.dedicated && b.manager === "platform" && !b.instance_id && appSlug(b.app_id) && (b.state === "requested" || b.state === "failed") ? (
                      <div className="mt-1">
                        <Button size="sm" onClick={() => setAssigning(b)}>
                          Assign instance
                        </Button>
                      </div>
                    ) : null}
                  </div>
                ),
              },
              { id: "mode", header: "Mode", className: "text-fg-muted", cell: (b) => `${b.mode}, managed by the ${b.manager}` },
              { id: "where", header: "Where", className: "font-mono text-small break-all text-fg-muted", cell: bindingPlace },
            ]}
          />
        )}
      </QueryView>
      {assigning ? <AssignDialog tid={tid} binding={assigning} app={appSlug(assigning.app_id)!} onClose={() => setAssigning(null)} /> : null}
    </Section>
  );
}
