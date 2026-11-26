// SPDX-License-Identifier: Apache-2.0
// Rename, suspend, resume, delete and restore: changes to the tenant's record, which operator scope allows.
import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { CirclePause, CirclePlay, Pencil, Trash2, Undo2 } from "lucide-react";
import { useApp } from "../app/context";
import { keys } from "../app/queries";
import { errorText } from "../app/states";
import type { Tenant } from "../lib/types";
import { Button, Dialog, Field, Input, useToast } from "../ui";
import { operatorKeys, useOperatorApi } from "./api";

type Action = "rename" | "suspend" | "resume" | "delete" | "restore";

const done: Record<Action, string> = {
  rename: "Tenant renamed",
  suspend: "Tenant suspended",
  resume: "Tenant resumed",
  delete: "Tenant deleted; it can be restored until the purge date",
  restore: "Tenant restored",
};

export function TenantActions({ tenant: t }: { tenant: Tenant }) {
  const { ep } = useApp();
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [dialog, setDialog] = useState<Action | null>(null);
  const [text, setText] = useState(""); // the new name, or the reason
  const [grace, setGrace] = useState("");
  const [slug, setSlug] = useState("");
  const open = (d: Action, initial = "") => {
    setText(initial);
    setGrace("");
    setSlug("");
    change.reset();
    setDialog(d);
  };
  const change = useMutation({
    mutationFn: (d: Action) => {
      switch (d) {
        case "rename":
          return ep.renameTenant(t.id, text.trim(), t.version);
        case "suspend":
          return api.suspend(t.id, text.trim());
        case "resume":
          return api.resume(t.id);
        case "delete":
          return api.remove(t.id, grace.trim(), text.trim(), t.version);
        case "restore":
          return api.restore(t.id);
      }
    },
    onSuccess: (after, d) => {
      qc.setQueryData(keys.tenant(t.id), after);
      void qc.invalidateQueries({ queryKey: operatorKeys.all });
      void qc.invalidateQueries({ queryKey: keys.tenants });
      setDialog(null);
      toast.success(done[d]);
    },
    // someone else changed it: show what it is now, so that trying again works
    onError: () => void qc.invalidateQueries({ queryKey: keys.tenant(t.id) }),
  });
  const graceOk = grace.trim() === "" || (/^\d{1,3}$/.test(grace.trim()) && Number(grace) <= 365);
  const ready =
    dialog === "resume" || dialog === "restore" || (dialog === "delete" ? slug.trim() === t.slug && graceOk : !!text.trim());
  const submit = () => dialog && ready && change.mutate(dialog);
  const footer = (label: string, danger = false) => (
    <>
      <Button onClick={() => setDialog(null)}>Cancel</Button>
      <Button type="submit" variant={danger ? "danger" : "primary"} loading={change.isPending} disabled={!ready}>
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
      {t.status === "active" || t.status === "suspended" ? (
        <Button icon={<Trash2 className="size-3.5" />} onClick={() => open("delete")}>
          Delete
        </Button>
      ) : null}
      {t.status === "pending_deletion" ? (
        <Button variant="primary" icon={<Undo2 className="size-3.5" />} onClick={() => open("restore")}>
          Restore
        </Button>
      ) : null}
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
      <Dialog
        open={dialog === "delete"}
        onClose={() => setDialog(null)}
        title={`Delete ${t.name}?`}
        description="Its members lose access at once. It can be restored until the purge date; after that its data is deleted in every app and cannot be recovered."
        onSubmit={submit}
        footer={footer("Delete tenant", true)}
      >
        <Field
          label="Days until the purge"
          hint="0 to 365; with 0 it is purged within about a minute. Empty: this installation's grace period (30 days unless changed)."
          error={graceOk ? undefined : "A whole number from 0 to 365."}
        >
          {(id) => <Input id={id} inputMode="numeric" value={grace} onChange={(e) => setGrace(e.target.value)} />}
        </Field>
        <Field label="Reason (optional)" hint="Shown to operators while the deletion is pending, and kept in its audit log.">
          {(id) => <Input id={id} value={text} onChange={(e) => setText(e.target.value)} />}
        </Field>
        <Field label={`Type ${t.slug} to confirm`} error={error}>
          {(id) => <Input id={id} value={slug} onChange={(e) => setSlug(e.target.value)} autoComplete="off" spellCheck={false} />}
        </Field>
      </Dialog>
      <Dialog
        open={dialog === "restore"}
        onClose={() => setDialog(null)}
        title={`Restore ${t.name}?`}
        description="The deletion is called off, and it returns to the status it had before: a suspended tenant stays suspended."
        onSubmit={submit}
        footer={footer("Restore tenant")}
      >
        {error ? <p className="text-xs text-danger">{error}</p> : null}
      </Dialog>
    </>
  );
}
