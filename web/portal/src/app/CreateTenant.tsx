// SPDX-License-Identifier: Apache-2.0
// A person creating an organisation of their own, offered where the installation lets them (MATURA_TENANT_SIGNUP).
import { useState } from "react";
import { useNavigate } from "@tanstack/react-router";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useApp } from "./context";
import { keys } from "./queries";
import { creationError, SLUG_RULE, slugify, validSlug } from "../lib/slug";
import { Field, FormDialog, Input } from "../ui";
import { space, t } from "../i18n";

export function CreateTenant({ open, onClose }: { open: boolean; onClose: () => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [name, setName] = useState("");
  const [typed, setTyped] = useState<string>();
  const slug = typed ?? slugify(name); // suggested from the name until typed
  const create = useMutation({
    mutationFn: () => ep.createTenant(name.trim(), slug),
    onSuccess: async (made) => {
      await qc.invalidateQueries({ queryKey: keys.tenants });
      setName("");
      setTyped(undefined);
      onClose();
      void navigate({ to: "/t/$tid", params: { tid: made.id } });
    },
  });
  return (
    <FormDialog
      open={open}
      onClose={() => {
        create.reset();
        onClose();
      }}
      size="sm"
      title={t("Create an organisation")}
      description={t("You become its owner and can invite your team.")}
      submitLabel={t("Create")}
      loading={create.isPending}
      disabled={!name.trim() || !validSlug(slug)}
      onSubmit={() => create.mutate()}
      error={create.error ? creationError(create.error) : undefined}
      // the first that matches shows the server's words under its field
      fields={{ slug: /address name|slug/i, name: /\bname\b/i }}
    >
      {(errors) => (
        <>
          <Field label={t("Name")} error={errors.name}>
            {(id) => (
              <Input
                id={id}
                value={name}
                onChange={(e) => {
                  create.reset(); // what the server refused is being changed
                  setName(e.target.value);
                }}
                autoFocus
                placeholder={t("Acme Inc.")}
                maxLength={200}
              />
            )}
          </Field>
          <Field label={t("Address name")} hint={t(SLUG_RULE) + space + t("It cannot be changed later.")} error={errors.slug ?? (slug && !validSlug(slug) ? t(SLUG_RULE) : undefined)}>
            {(id) => (
              <Input
                id={id}
                value={slug}
                onChange={(e) => {
                  create.reset();
                  setTyped(e.target.value);
                }}
                autoComplete="off"
                spellCheck={false}
                maxLength={40}
              />
            )}
          </Field>
        </>
      )}
    </FormDialog>
  );
}
