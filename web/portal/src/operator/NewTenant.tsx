// SPDX-License-Identifier: Apache-2.0
// Creating an organisation for a customer: it has no member until the invited owner accepts (spec §5.3).
import { useState } from "react";
import { useNavigate } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { creationError, SLUG_RULE, slugify, validSlug } from "../lib/slug";
import { Field, FormDialog, Input, Select, useToast } from "../ui";
import { operatorKeys, tenantsChanged, useOperatorApi } from "./api";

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
      void tenantsChanged(qc);
      toast.success(`Organisation created; ${form.email.trim()} is invited to own it`);
      setForm(empty);
      onClose();
      void navigate({ to: "/operator/tenants/$tenantId", params: { tenantId: t.id } });
    },
  });
  // an address is not called wrong while it is still being typed
  const [left, setLeft] = useState(false);
  const badSlug = slug !== "" && !validSlug(slug);
  const email = form.email.trim();
  const goodEmail = /^[^\s@]+@[^\s@]+$/.test(email);
  const ready = !!form.name.trim() && validSlug(slug) && goodEmail;
  const set = (change: Partial<typeof empty>) => {
    create.reset(); // what the server refused is being changed
    setForm((f) => ({ ...f, ...change }));
  };
  const close = () => {
    create.reset();
    onClose();
  };
  return (
    <FormDialog
      open={open}
      onClose={close}
      title="New organisation"
      description="The owner gets an invitation and has the organisation once they accept it. You do not become a member."
      size="lg"
      submitLabel="Create organisation"
      loading={create.isPending}
      disabled={!ready}
      onSubmit={() => create.mutate()}
      error={create.error ? creationError(create.error) : undefined}
      // the first that matches shows the server's words under its field
      fields={{ slug: /address name|slug/i, email: /e-?mail|owner/i, plan: /\bplan\b/i, name: /\bname\b/i }}
    >
      {(errors) => (
        <>
          <Field label="Name" error={errors.name}>
            {(id) => <Input id={id} value={form.name} onChange={(e) => set({ name: e.target.value })} autoFocus maxLength={200} />}
          </Field>
          <Field label="Address name" hint={`${SLUG_RULE} It cannot be changed later.`} error={errors.slug ?? (badSlug ? SLUG_RULE : undefined)}>
            {(id) => <Input id={id} value={slug} onChange={(e) => set({ slug: e.target.value })} autoComplete="off" spellCheck={false} maxLength={40} />}
          </Field>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="Kind">
              {(id) => (
                <Select id={id} value={form.kind} onChange={(e) => set({ kind: e.target.value })}>
                  <option value="company">company</option>
                  <option value="shared">shared</option>
                  <option value="personal">personal</option>
                </Select>
              )}
            </Field>
            <Field label="Plan" error={errors.plan ?? (plans.isError ? "Couldn't load the plans." : undefined)}>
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
          <Field label="Owner's email" error={errors.email ?? (left && email && !goodEmail ? "Enter an email address, such as ana@example.com." : undefined)}>
            {(id) => <Input id={id} type="email" autoComplete="off" onBlur={() => setLeft(true)} value={form.email} onChange={(e) => set({ email: e.target.value })} />}
          </Field>
        </>
      )}
    </FormDialog>
  );
}
