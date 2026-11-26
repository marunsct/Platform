// SPDX-License-Identifier: Apache-2.0
// Rename, suspend and resume: changes to the tenant's record, which operator scope allows.
import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { CirclePause, CirclePlay, Pencil } from "lucide-react";
import { useApp } from "../app/context";
import { keys } from "../app/queries";
import { errorText } from "../app/states";
import type { Tenant } from "../lib/types";
import { Button, Dialog, Field, Input, useToast } from "../ui";
import { operatorKeys, useOperatorApi } from "./api";

export function TenantActions({ tenant: t }: { tenant: Tenant }) {
  const { ep } = useApp();
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [dialog, setDialog] = useState<"rename" | "suspend" | "resume" | null>(null);
  const [text, setText] = useState("");
  const open = (d: typeof dialog, initial = "") => {
    setText(initial);
    change.reset();
    setDialog(d);
  };
  const change = useMutation({
    mutationFn: (d: "rename" | "suspend" | "resume") =>
      d === "rename" ? ep.renameTenant(t.id, text.trim(), t.version) : d === "suspend" ? api.suspend(t.id, text.trim()) : api.resume(t.id),
    onSuccess: (after, d) => {
      qc.setQueryData(keys.tenant(t.id), after);
      void qc.invalidateQueries({ queryKey: operatorKeys.all });
      void qc.invalidateQueries({ queryKey: keys.tenants });
      setDialog(null);
      toast.success(d === "rename" ? "Tenant renamed" : d === "suspend" ? "Tenant suspended" : "Tenant resumed");
    },
    // someone else changed it: show what it is now, so that trying again works
    onError: () => void qc.invalidateQueries({ queryKey: keys.tenant(t.id) }),
  });
  const submit = () => dialog && (dialog === "resume" || text.trim()) && change.mutate(dialog);
  const footer = (label: string, danger = false) => (
    <>
      <Button onClick={() => setDialog(null)}>Cancel</Button>
      <Button type="submit" variant={danger ? "danger" : "primary"} loading={change.isPending} disabled={dialog !== "resume" && !text.trim()}>
        {label}
      </Button>
    </>
  );
  const error = change.error ? errorText(change.error) : undefined;

  if (t.status === "deleting" || t.status === "deleted") return null;
  return (
    <>
      <Button icon={<Pencil className="size-3.5" />} onClick={() => open("rename", t.name)}>
        Rename
      </Button>
      {t.status === "active" ? (
        <Button icon={<CirclePause className="size-3.5" />} onClick={() => open("suspend")}>
          Suspend
        </Button>
      ) : null}
      {t.status === "suspended" ? (
        <Button variant="primary" icon={<CirclePlay className="size-3.5" />} onClick={() => open("resume")}>
          Resume
        </Button>
      ) : null}
      <Dialog open={dialog === "rename"} onClose={() => setDialog(null)} title="Rename tenant" onSubmit={submit} footer={footer("Save")}>
        <Field label="Name" error={error}>
          {(id) => <Input id={id} value={text} onChange={(e) => setText(e.target.value)} autoFocus maxLength={200} />}
        </Field>
      </Dialog>
      <Dialog
        open={dialog === "suspend"}
        onClose={() => setDialog(null)}
        title={`Suspend ${t.name}?`}
        description="Its members cannot sign in to it or use its API until you resume it. No data is removed."
        onSubmit={submit}
        footer={footer("Suspend tenant", true)}
      >
        <Field label="Reason" hint="Kept with the tenant and in its audit log; operators see it here." error={error}>
          {(id) => <Input id={id} value={text} onChange={(e) => setText(e.target.value)} autoFocus />}
        </Field>
      </Dialog>
      <Dialog
        open={dialog === "resume"}
        onClose={() => setDialog(null)}
        title={`Resume ${t.name}?`}
        description="Its members can sign in to it and use it again."
        onSubmit={submit}
        footer={footer("Resume tenant")}
      >
        {error ? <p className="text-xs text-danger">{error}</p> : null}
      </Dialog>
    </>
  );
}
