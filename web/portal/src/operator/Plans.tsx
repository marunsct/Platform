// SPDX-License-Identifier: Apache-2.0
// The installation's plans: what a tenant on each may use. Where a plan keeps data and its other limits are set through
// the API; saving here keeps them.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Tags } from "lucide-react";
import { PageHeader, QueryView, errorText } from "../app/states";
import { Badge, Button, DataTable, EmptyState, Field, FormDialog, Input, useToast, type Column } from "../ui";
import { operatorKeys, plansChanged, useOperatorApi, type Plan, type PlanBody } from "./api";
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
      void plansChanged(qc);
      toast.success(plan ? `Plan ${p.name} saved` : `Plan ${p.name} created`);
      onClose();
    },
  });
  const ready = planID.test(id) && validLimits(limits);
  return (
    <FormDialog
      open
      onClose={onClose}
      title={plan ? `Edit ${plan.name}` : "New plan"}
      description="Limits apply at once to every organisation on the plan. What they already use stays; only additions are refused."
      size="lg"
      submitLabel={plan ? "Save" : "Create plan"}
      loading={save.isPending}
      disabled={!ready}
      onSubmit={() => save.mutate()}
      error={save.error ? errorText(save.error) : undefined}
    >
      {plan ? null : (
        <Field label="Plan id" hint="Lower-case letters, digits, _ or -. It cannot be changed later.">
          {(fid) => <Input id={fid} value={id} onChange={(e) => setID(e.target.value)} autoFocus autoComplete="off" spellCheck={false} maxLength={40} />}
        </Field>
      )}
      <Field label="Name">{(fid) => <Input id={fid} value={name} onChange={(e) => setName(e.target.value)} placeholder={id} autoFocus={!!plan} />}</Field>
      <LimitFields value={limits} onChange={setLimits} />
    </FormDialog>
  );
}

const limit = (v: number | undefined) => (v === undefined || v < 0 ? "no limit" : v);

export function PlansPage() {
  const api = useOperatorApi();
  const plans = useQuery({ queryKey: operatorKeys.plans, queryFn: api.plans });
  const [editing, setEditing] = useState<Plan | "new" | null>(null);
  const count = (id: string, header: string, key: "max_members" | "max_workspaces" | "max_agents"): Column<Plan> => ({
    id,
    header,
    align: "right",
    className: "tabular-nums",
    cell: (p) => limit(p.limits[key]),
  });
  const columns: Column<Plan>[] = [
    {
      id: "plan",
      header: "Plan",
      priority: 1,
      cell: (p) => (
        <div className="py-1">
          <div className="font-medium text-fg">{p.name}</div>
          <div className="font-mono text-caption font-normal text-fg-muted">{p.id}</div>
        </div>
      ),
    },
    count("members", "Members", "max_members"),
    count("workspaces", "Workspaces", "max_workspaces"),
    count("agents", "Agents", "max_agents"),
    { id: "apps", header: "Apps", className: "text-fg-muted", cell: (p) => (!p.limits.apps || p.limits.apps.includes("*") ? "any app" : p.limits.apps.join(", ") || "none") },
    {
      id: "data",
      header: "Data",
      className: "text-fg-muted",
      cell: (p) => (
        <span>
          {p.data_mode_required ?? p.data_mode_default} {p.dedicated ? <Badge>dedicated server</Badge> : null}
        </span>
      ),
    },
    {
      id: "actions",
      header: <span className="sr-only">Actions</span>,
      align: "right",
      cell: (p) => (
        <Button size="sm" variant="ghost" aria-label={`Edit ${p.name}`} onClick={() => setEditing(p)}>
          Edit
        </Button>
      ),
    },
  ];
  return (
    <>
      <PageHeader
        title="Plans"
        description="What organisations on each plan may use. An organisation's own record sets its plan and any limits of its own."
        actions={
          <Button variant="primary" icon={<Plus className="size-3.5" />} onClick={() => setEditing("new")}>
            New plan
          </Button>
        }
      />
      <QueryView query={plans}>
        {(list) => (
          <DataTable
            label="Plans"
            columns={columns}
            rows={list}
            rowKey={(p) => p.id}
            empty={
              <EmptyState icon={<Tags />} title="No plans">
                An organisation without a plan has no limits.
              </EmptyState>
            }
          />
        )}
      </QueryView>
      {editing ? <PlanDialog plan={editing === "new" ? null : editing} onClose={() => setEditing(null)} /> : null}
    </>
  );
}
