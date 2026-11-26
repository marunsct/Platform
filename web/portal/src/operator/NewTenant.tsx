// SPDX-License-Identifier: Apache-2.0
// Creating a tenant for a customer: it has no member until the invited owner accepts (spec §5.3).
import { useState } from "react";
import { useNavigate } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { slugify } from "../app/CreateTenant";
import { errorText } from "../app/states";
import { Button, Dialog, Field, Input, Select, useToast } from "../ui";
import { operatorKeys, useOperatorApi } from "./api";

const empty = { name: "", slug: undefined as string | undefined, kind: "company", plan: "", email: "" };

export function NewTenantDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const [form, setForm] = useState(empty);
  const plans = useQuery({ queryKey: operatorKeys.plans, queryFn: api.plans, enabled: open });
  const slug = form.slug ?? slugify(form.name); // suggested from the name until typed
  const create = useMutation({
    mutationFn: () => api.createTenant({ name: form.name.trim(), slug, kind: form.kind, owner_email: form.email.trim(), ...(form.plan ? { plan: form.plan } : {}) }),
    onSuccess: (t) => {
      void qc.invalidateQueries({ queryKey: operatorKeys.all });
      toast.success(`Tenant created; ${form.email.trim()} is invited to own it`);
      setForm(empty);
      onClose();
      void navigate({ to: "/operator/tenants/$tenantId", params: { tenantId: t.id } });
    },
  });
  const ready = !!form.name.trim() && !!slug && /^[^\s@]+@[^\s@]+$/.test(form.email.trim());
  const set = (change: Partial<typeof empty>) => setForm((f) => ({ ...f, ...change }));
  const close = () => {
    create.reset();
    onClose();
  };
  return (
    <Dialog
      open={open}
      onClose={close}
      title="New tenant"
      description="The owner gets an email invitation and has the organisation once they accept it. You do not become a member."
      onSubmit={() => ready && create.mutate()}
      footer={
        <>
          <Button onClick={close}>Cancel</Button>
          <Button type="submit" variant="primary" loading={create.isPending} disabled={!ready}>
            Create tenant
          </Button>
        </>
      }
    >
      <Field label="Name">{(id) => <Input id={id} value={form.name} onChange={(e) => set({ name: e.target.value })} autoFocus maxLength={200} />}</Field>
      <Field label="Address name" hint="3 to 40 lower-case letters, digits or hyphens. It cannot be changed later.">
        {(id) => <Input id={id} value={slug} onChange={(e) => set({ slug: e.target.value })} autoComplete="off" spellCheck={false} maxLength={40} />}
      </Field>
      <div className="grid grid-cols-2 gap-3">
        <Field label="Kind">
          {(id) => (
            <Select id={id} value={form.kind} onChange={(e) => set({ kind: e.target.value })}>
              <option value="company">company</option>
              <option value="shared">shared</option>
              <option value="personal">personal</option>
            </Select>
          )}
        </Field>
        <Field label="Plan" error={plans.isError ? "Couldn't load the plans." : undefined}>
          {(id) => (
            <Select id={id} value={form.plan} onChange={(e) => set({ plan: e.target.value })}>
              <option value="">none (no limits)</option>
              {plans.data?.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
            </Select>
          )}
        </Field>
      </div>
      <Field label="Owner's email" error={create.error ? errorText(create.error) : undefined}>
        {(id) => <Input id={id} type="email" autoComplete="off" value={form.email} onChange={(e) => set({ email: e.target.value })} />}
      </Field>
    </Dialog>
  );
}
