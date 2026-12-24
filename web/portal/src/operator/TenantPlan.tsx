// SPDX-License-Identifier: Apache-2.0
// A tenant's plan and its own limits on top of it.
import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { keys } from "../app/queries";
import { errorText } from "../app/states";
import type { Tenant } from "../lib/types";
import { Button, Field, FormDialog, Select, useToast } from "../ui";
import { auditChanged, operatorKeys, useOperatorApi, type Entitlements } from "./api";
import { LimitFields, applyLimits, formOf, validLimits } from "./limits";

function PlanDialog({ tid, current, onClose }: { tid: string; current: Entitlements; onClose: () => void }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [before] = useState(() => ({ plan: current.plan?.id ?? "", overrides: formOf(current.overrides) }));
  const [plan, setPlan] = useState(before.plan);
  const [overrides, setOverrides] = useState(before.overrides);
  const plans = useQuery({ queryKey: operatorKeys.plans, queryFn: api.plans });
  // while it is saved the dialog is out of the way and the page already names the new plan
  const [sending, setSending] = useState(false);
  const hidden = useRef(false);
  hidden.current = sending;
  const save = useMutation({
    mutationFn: async () => {
      // the overrides are replaced as a whole: change what was changed here in what is stored now
      const now = await api.entitlements(tid);
      return api.putTenantPlan(tid, {
        plan: plan !== before.plan ? plan : (now.plan?.id ?? ""),
        overrides: applyLimits(now.overrides ?? {}, before.overrides, overrides),
      });
    },
    onMutate: async () => {
      const key = operatorKeys.entitlements(tid);
      await Promise.all([qc.cancelQueries({ queryKey: key }), qc.cancelQueries({ queryKey: keys.tenant(tid), exact: true })]);
      const was = { entitlements: qc.getQueryData<Entitlements>(key), tenant: qc.getQueryData<Tenant>(keys.tenant(tid)) };
      if (plan !== before.plan) {
        const chosen = plans.data?.find((p) => p.id === plan);
        if (was.entitlements) qc.setQueryData(key, { ...was.entitlements, plan: chosen ? { id: chosen.id, name: chosen.name } : null });
        if (was.tenant) qc.setQueryData<Tenant>(keys.tenant(tid), { ...was.tenant, plan: plan || null });
      }
      return was;
    },
    onSuccess: (e) => {
      qc.setQueryData(operatorKeys.entitlements(tid), e);
      toast.success("Plan saved");
      onClose();
    },
    onError: (e, _v, was) => {
      if (was?.entitlements) qc.setQueryData(operatorKeys.entitlements(tid), was.entitlements);
      if (was?.tenant) qc.setQueryData(keys.tenant(tid), was.tenant);
      setSending(false); // back, with what was typed
      toast.error("Couldn't save the plan", errorText(e));
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: keys.tenant(tid), exact: true });
      void qc.invalidateQueries({ queryKey: operatorKeys.tenantLists });
      void auditChanged(qc);
    },
  });
  const ready = plans.isSuccess && validLimits(overrides);
  return (
    <FormDialog
      open={!sending}
      // closing it to get it out of the way is not closing it
      onClose={() => !hidden.current && onClose()}
      title="Plan and limits"
      description="What this organisation already uses stays; only additions are refused. Where its data is does not move."
      size="lg"
      submitLabel="Save"
      disabled={!ready}
      onSubmit={() => {
        setSending(true);
        save.mutate();
      }}
      error={save.error ? errorText(save.error) : undefined}
    >
      <Field label="Plan" error={plans.isError ? "Couldn't load the plans." : undefined}>
        {(id) => (
          <Select id={id} value={plan} onChange={(e) => setPlan(e.target.value)} disabled={!plans.isSuccess}>
            <option value="">none (no limits)</option>
            {(plans.data ?? (current.plan ? [current.plan] : [])).map((p) => (
              <option key={p.id} value={p.id}>
                {p.name || p.id}
              </option>
            ))}
          </Select>
        )}
      </Field>
      <fieldset className="flex flex-col gap-4">
        <legend className="mb-3 text-small font-medium text-fg">This organisation's own limits</legend>
        <LimitFields value={overrides} onChange={setOverrides} overrides />
      </fieldset>
    </FormDialog>
  );
}

export function ChangePlan({ tid, current }: { tid: string; current: Entitlements }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button size="sm" onClick={() => setOpen(true)}>
        Change plan
      </Button>
      {open ? <PlanDialog tid={tid} current={current} onClose={() => setOpen(false)} /> : null}
    </>
  );
}
