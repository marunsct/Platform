// SPDX-License-Identifier: Apache-2.0
// The installation's plans: what a tenant on each may use. Where a plan keeps data and its other limits are set through
// the API; saving here keeps them.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Tags } from "lucide-react";
import { PageHeader, QueryView, errorText } from "../app/states";
import { Badge, Button, Dialog, EmptyState, Field, Input, Table, Td, Th, THead, Tr, useToast } from "../ui";
import { operatorKeys, useOperatorApi, type Plan, type PlanBody } from "./api";
import { LimitFields, applyLimits, formOf, validLimits } from "./limits";

const planID = /^[a-z0-9][a-z0-9_-]{0,39}$/;

function PlanDialog({ plan, onClose }: { plan: Plan | null; onClose: () => void }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [before] = useState(() => ({ name: plan?.name ?? "", limits: formOf(plan?.limits) }));
  const [id, setID] = useState(plan?.id ?? "");
  const [name, setName] = useState(before.name);
  const [limits, setLimits] = useState(before.limits);
  const save = useMutation({
    mutationFn: async () => {
      const current = (await api.plans()).find((p) => p.id === id);
      if (!plan && current) throw new Error(`There is already a plan ${id}; edit it instead.`);
      if (plan && !current) throw new Error("This plan no longer exists.");
      // the whole plan is replaced: send everything stored, with only what was changed here
      const { id: _, ...stored }: Partial<Plan> = current ?? {};
      const body: PlanBody = {
        ...stored,
        name: !plan || name !== before.name ? name.trim() : current!.name,
        limits: applyLimits(current?.limits ?? {}, before.limits, limits),
      };
      return api.putPlan(id, body);
    },
    onSuccess: (p) => {
      void qc.invalidateQueries({ queryKey: operatorKeys.all });
      toast.success(plan ? `Plan ${p.name} saved` : `Plan ${p.name} created`);
      onClose();
    },
  });
  const ready = planID.test(id) && validLimits(limits);
  return (
    <Dialog
      open
      onClose={onClose}
      title={plan ? `Edit ${plan.name}` : "New plan"}
      description="Limits apply at once to every tenant on the plan. What they already use stays; only additions are refused."
      className="w-[min(520px,calc(100vw-32px))]"
      onSubmit={() => ready && save.mutate()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={save.isPending} disabled={!ready}>
            {plan ? "Save" : "Create plan"}
          </Button>
        </>
      }
    >
      {plan ? null : (
        <Field label="Plan id" hint="Lower-case letters, digits, _ or -. It cannot be changed later.">
          {(fid) => <Input id={fid} value={id} onChange={(e) => setID(e.target.value)} autoFocus autoComplete="off" spellCheck={false} maxLength={40} />}
        </Field>
      )}
      <Field label="Name">{(fid) => <Input id={fid} value={name} onChange={(e) => setName(e.target.value)} placeholder={id} autoFocus={!!plan} />}</Field>
      <LimitFields value={limits} onChange={setLimits} />
      {save.error ? (
        <p role="alert" className="text-xs text-danger">
          {errorText(save.error)}
        </p>
      ) : null}
    </Dialog>
  );
}

const limit = (v: number | undefined) => (v === undefined || v < 0 ? "no limit" : v);

export function PlansPage() {
  const api = useOperatorApi();
  const plans = useQuery({ queryKey: operatorKeys.plans, queryFn: api.plans });
  const [editing, setEditing] = useState<Plan | "new" | null>(null);
  return (
    <>
      <PageHeader
        title="Plans"
        description="What tenants on each plan may use. A tenant's own record sets its plan and any limits of its own."
        actions={
          <Button variant="primary" icon={<Plus className="size-3.5" />} onClick={() => setEditing("new")}>
            New plan
          </Button>
        }
      />
      <QueryView query={plans}>
        {(list) =>
          list.length === 0 ? (
            <EmptyState icon={<Tags />} title="No plans">
              A tenant without a plan has no limits.
            </EmptyState>
          ) : (
            <Table>
              <THead>
                <tr>
                  <Th>Plan</Th>
                  <Th className="text-right">Members</Th>
                  <Th className="text-right">Workspaces</Th>
                  <Th className="text-right">Agents</Th>
                  <Th className="hidden md:table-cell">Apps</Th>
                  <Th className="hidden md:table-cell">Data</Th>
                  <Th aria-label="Actions" />
                </tr>
              </THead>
              <tbody>
                {list.map((p) => (
                  <Tr key={p.id}>
                    <Td>
                      <div className="font-medium text-fg">{p.name}</div>
                      <div className="font-mono text-xs text-fg-muted">{p.id}</div>
                    </Td>
                    <Td className="text-right tabular-nums">{limit(p.limits.max_members)}</Td>
                    <Td className="text-right tabular-nums">{limit(p.limits.max_workspaces)}</Td>
                    <Td className="text-right tabular-nums">{limit(p.limits.max_agents)}</Td>
                    <Td className="hidden text-fg-muted md:table-cell">
                      {!p.limits.apps || p.limits.apps.includes("*") ? "any app" : p.limits.apps.join(", ") || "none"}
                    </Td>
                    <Td className="hidden text-fg-muted md:table-cell">
                      {p.data_mode_required ?? p.data_mode_default} {p.dedicated ? <Badge>dedicated server</Badge> : null}
                    </Td>
                    <Td className="text-right">
                      <Button size="sm" variant="ghost" aria-label={`Edit ${p.name}`} onClick={() => setEditing(p)}>
                        Edit
                      </Button>
                    </Td>
                  </Tr>
                ))}
              </tbody>
            </Table>
          )
        }
      </QueryView>
      {editing ? <PlanDialog plan={editing === "new" ? null : editing} onClose={() => setEditing(null)} /> : null}
    </>
  );
}
