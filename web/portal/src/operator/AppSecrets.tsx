// SPDX-License-Identifier: Apache-2.0
// The secrets an app's backend signs in to maturad with (change feed, snapshots, database credentials).
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { KeyRound, Plus } from "lucide-react";
import { QueryView, errorText, formatDateTime } from "../app/states";
import { Badge, Button, ConfirmDialog, DataTable, EmptyState, Field, FormDialog, Input, OnceDialog, Section, useToast, type Once } from "../ui";
import { auditChanged, operatorKeys, useOperatorApi, type AppSecret } from "./api";

/** By the address name, so that it does not wait for the list of apps; name is what to call the app. */
export function AppSecrets({ slug, name }: { slug: string; name: string }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [label, setLabel] = useState<string | null>(null);
  const [once, setOnce] = useState<Once | null>(null);
  const [revoking, setRevoking] = useState<AppSecret | null>(null);
  const secrets = useQuery({ queryKey: operatorKeys.appSecrets(slug), queryFn: () => api.appSecrets(slug) });
  const refresh = () => Promise.all([qc.invalidateQueries({ queryKey: operatorKeys.appSecrets(slug) }), auditChanged(qc)]);
  const add = useMutation({
    // the reply holds the secret: it goes to the dialog and is not kept with the mutation
    mutationFn: async (called: string) => {
      const s = await api.createAppSecret(slug, called);
      setOnce({
        title: "New app secret",
        label: "Secret",
        value: s.secret ?? "",
        hint: `The app signs in with client id ${s.client_id} and this secret (HTTP Basic).`,
        also: [{ label: "Client id", value: s.client_id }],
      });
    },
    onSuccess: () => setLabel(null),
    onSettled: refresh, // it may have been made though the reply was lost
  });
  const revoke = useMutation({
    mutationFn: (s: AppSecret) => api.revokeAppSecret(slug, s.id),
    onSuccess: () => toast.success("Secret revoked"),
    onError: (e) => toast.error("Couldn't revoke the secret", errorText(e)),
    onSettled: () => {
      setRevoking(null);
      return refresh();
    },
  });
  const start = () => {
    add.reset();
    setLabel("");
  };
  return (
    <Section
      title="Secrets"
      label="Secrets"
      action={
        <Button size="sm" icon={<Plus className="size-3.5" />} onClick={start}>
          New secret
        </Button>
      }
    >
      <QueryView query={secrets} rows={2}>
        {(list) => (
          <DataTable
            label="Secrets"
            rows={list}
            rowKey={(s) => s.id}
            empty={
              <EmptyState icon={<KeyRound />} title="No secrets">
                The app's backend needs one to read its change feed and database credentials.
              </EmptyState>
            }
            columns={[
              { id: "label", header: "Label", priority: 1, className: "font-medium text-fg", cell: (s) => s.label || <span className="text-fg-muted">no label</span> },
              { id: "created", header: "Created", className: "text-fg-muted", cell: (s) => formatDateTime(s.created_at) },
              { id: "used", header: "Last used", className: "text-fg-muted", cell: (s) => (s.last_used_at ? formatDateTime(s.last_used_at) : "never") },
              {
                id: "actions",
                header: <span className="sr-only">Actions</span>,
                align: "right",
                cell: (s) =>
                  s.revoked_at ? (
                    <Badge>revoked</Badge>
                  ) : (
                    <Button size="sm" variant="danger-ghost" onClick={() => setRevoking(s)}>
                      Revoke
                    </Button>
                  ),
              },
            ]}
          />
        )}
      </QueryView>
      <FormDialog
        open={label !== null}
        onClose={() => setLabel(null)}
        title={`New secret for ${name}`}
        description="Secrets in use keep working; revoke an old one once the app uses the new one."
        submitLabel="Create secret"
        loading={add.isPending}
        onSubmit={() => add.mutate(label?.trim() ?? "")}
        error={add.error ? errorText(add.error) : undefined}
      >
        <Field label="Label" hint="Where it is used, to tell secrets apart.">
          {(id) => <Input id={id} autoFocus value={label ?? ""} onChange={(e) => setLabel(e.target.value)} placeholder="e.g. production" />}
        </Field>
      </FormDialog>
      <OnceDialog secret={once} onClose={() => setOnce(null)} />
      <ConfirmDialog
        open={revoking !== null}
        onClose={() => setRevoking(null)}
        onConfirm={() => revoking && revoke.mutate(revoking)}
        loading={revoke.isPending}
        danger
        title={`Revoke ${revoking?.label || "this secret"}?`}
        description="It stops working at once. A backend that still uses it is refused until you give it another."
        confirmLabel="Revoke"
      />
    </Section>
  );
}
