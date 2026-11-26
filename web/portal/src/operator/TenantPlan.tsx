// SPDX-License-Identifier: Apache-2.0
// A tenant's plan and its own limits on top of it.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { keys } from "../app/queries";
import { errorText } from "../app/states";
import { Button, Dialog, Field, Select, useToast } from "../ui";
import { operatorKeys, useOperatorApi, type Entitlements } from "./api";
import { LimitFields, applyLimits, formOf, validLimits } from "./limits";

function PlanDialog({ tid, current, onClose }: { tid: string; current: Entitlements; onClose: () => void }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [before] = useState(() => ({ plan: current.plan?.id ?? "", overrides: formOf(current.overrides) }));
  const [plan, setPlan] = useState(before.plan);
  const [overrides, setOverrides] = useState(before.overrides);
  const plans = useQuery({ queryKey: operatorKeys.plans, queryFn: api.plans });
  const save = useMutation({
    mutationFn: async () => {
      // the overrides are replaced as a whole: change what was changed here in what is stored now
      const now = await api.entitlements(tid);
      return api.putTenantPlan(tid, {
        plan: plan !== before.plan ? plan : (now.plan?.id ?? ""),
        overrides: applyLimits(now.overrides ?? {}, before.overrides, overrides),
      });
    },
    onSuccess: (e) => {
      qc.setQueryData(operatorKeys.entitlements(tid), e);
      void qc.invalidateQueries({ queryKey: keys.tenant(tid) });
      void qc.invalidateQueries({ queryKey: operatorKeys.all });
      toast.success("Plan saved");
      onClose();
    },
  });
  const ready = plans.isSuccess && validLimits(overrides);
  return (
    <Dialog
      open
      onClose={onClose}
      title="Plan and limits"
      description="What this tenant already uses stays; only additions are refused. Where its data is does not move."
      className="w-[min(520px,calc(100vw-32px))]"
      onSubmit={() => ready && save.mutate()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={save.isPending} disabled={!ready}>
            Save
          </Button>
        </>
      }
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
        <legend className="mb-3 text-xs font-medium text-fg">This tenant's own limits</legend>
        <LimitFields value={overrides} onChange={setOverrides} overrides />
      </fieldset>
      {save.error ? (
        <p role="alert" className="text-xs text-danger">
          {errorText(save.error)}
        </p>
      ) : null}
    </Dialog>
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
