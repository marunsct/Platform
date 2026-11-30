// SPDX-License-Identifier: Apache-2.0
// A person creating an organisation of their own, offered where the installation lets them (MATURA_TENANT_SIGNUP).
import { useState } from "react";
import { useNavigate } from "@tanstack/react-router";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useApp } from "./context";
import { keys } from "./queries";
import { errorText } from "./states";
import { Button, Dialog, Field, Input } from "../ui";

export function slugify(name: string): string {
  return name
    .toLowerCase()
    .normalize("NFKD")
    .replace(/[̀-ͯ]/g, "")
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 40);
}

export function CreateTenant({ open, onClose }: { open: boolean; onClose: () => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [name, setName] = useState("");
  const create = useMutation({
    mutationFn: () => ep.createTenant(name.trim(), slugify(name)),
    onSuccess: async (t) => {
      await qc.invalidateQueries({ queryKey: keys.tenants });
      setName("");
      onClose();
      void navigate({ to: "/t/$tid", params: { tid: t.id } });
    },
  });
  return (
    <Dialog
      open={open}
      onClose={onClose}
      size="sm"
      title="Create an organisation"
      description="You become its owner and can invite your team."
      onSubmit={() => name.trim() && create.mutate()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={create.isPending} disabled={!name.trim()}>
            Create
          </Button>
        </>
      }
    >
      <Field label="Name" hint={name.trim() ? `Address name: ${slugify(name) || "—"}` : undefined} error={create.error ? errorText(create.error) : undefined}>
        {(id) => <Input id={id} value={name} onChange={(e) => setName(e.target.value)} autoFocus placeholder="Acme Inc." maxLength={200} />}
      </Field>
    </Dialog>
  );
}
