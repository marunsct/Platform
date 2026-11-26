// SPDX-License-Identifier: Apache-2.0
// The secrets an app's backend signs in to maturad with (change feed, snapshots, database credentials).
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { KeyRound, Plus } from "lucide-react";
import { QueryView, errorText, formatDateTime } from "../app/states";
import type { App } from "../lib/types";
import { Badge, Button, ConfirmDialog, Dialog, EmptyState, Field, Input, Table, Td, Th, THead, Tr, useToast } from "../ui";
import { operatorKeys, useOperatorApi, type AppSecret } from "./api";
import { OnceDialog, type Once } from "./OnceDialog";

export function AppSecrets({ app }: { app: App }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [label, setLabel] = useState<string | null>(null);
  const [once, setOnce] = useState<Once | null>(null);
  const [revoking, setRevoking] = useState<AppSecret | null>(null);
  const secrets = useQuery({ queryKey: operatorKeys.appSecrets(app.slug), queryFn: () => api.appSecrets(app.slug) });
  const refresh = () => qc.invalidateQueries({ queryKey: operatorKeys.appSecrets(app.slug) });
  const add = useMutation({
    // the reply holds the secret: it goes to the dialog and is not kept with the mutation
    mutationFn: async (name: string) => {
      const s = await api.createAppSecret(app.slug, name);
      setOnce({ title: "New app secret", label: "Secret", value: s.secret ?? "", hint: `The app signs in with client id ${s.client_id} and this secret (HTTP Basic).` });
    },
    onSuccess: () => setLabel(null),
    onSettled: refresh, // it may have been made though the reply was lost
  });
  const revoke = useMutation({
    mutationFn: (s: AppSecret) => api.revokeAppSecret(app.slug, s.id),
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
    <section aria-label="Secrets" className="mt-8">
      <div className="mb-3 flex items-center justify-between gap-3">
        <h2 className="text-sm font-semibold text-fg">Secrets</h2>
        <Button size="sm" icon={<Plus className="size-3.5" />} onClick={start}>
          New secret
        </Button>
      </div>
      <QueryView query={secrets} rows={2}>
        {(list) =>
          list.length === 0 ? (
            <EmptyState icon={<KeyRound />} title="No secrets">
              The app's backend needs one to read its change feed and database credentials.
            </EmptyState>
          ) : (
            <Table>
              <THead>
                <tr>
                  <Th>Label</Th>
                  <Th>Created</Th>
                  <Th className="hidden sm:table-cell">Last used</Th>
                  <Th className="w-24" aria-label="Actions" />
                </tr>
              </THead>
              <tbody>
                {list.map((s) => (
                  <Tr key={s.id}>
                    <Td className="font-medium text-fg">{s.label || <span className="text-fg-muted">no label</span>}</Td>
                    <Td className="text-fg-muted">{formatDateTime(s.created_at)}</Td>
                    <Td className="hidden text-fg-muted sm:table-cell">{s.last_used_at ? formatDateTime(s.last_used_at) : "never"}</Td>
                    <Td className="text-right">
                      {s.revoked_at ? (
                        <Badge>revoked</Badge>
                      ) : (
                        <Button size="sm" variant="ghost" onClick={() => setRevoking(s)}>
                          Revoke
                        </Button>
                      )}
                    </Td>
                  </Tr>
                ))}
              </tbody>
            </Table>
          )
        }
      </QueryView>
      <Dialog
        open={label !== null}
        onClose={() => setLabel(null)}
        title={`New secret for ${app.name}`}
        description="Secrets in use keep working; revoke an old one once the app uses the new one."
        onSubmit={() => add.mutate(label?.trim() ?? "")}
        footer={
          <>
            <Button onClick={() => setLabel(null)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={add.isPending}>
              Create secret
            </Button>
          </>
        }
      >
        <Field label="Label" hint="Where it is used, to tell secrets apart.">
          {(id) => <Input id={id} autoFocus value={label ?? ""} onChange={(e) => setLabel(e.target.value)} placeholder="e.g. production" />}
        </Field>
        {add.error ? <p className="text-xs text-danger">{errorText(add.error)}</p> : null}
      </Dialog>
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
    </section>
  );
}
