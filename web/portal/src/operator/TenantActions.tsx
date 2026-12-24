// SPDX-License-Identifier: Apache-2.0
// Rename, suspend, resume, delete and restore: changes to the tenant's record, which operator scope allows. Suspending
// and resuming show at once and are undone if the server refuses.
import { useState, type ReactNode } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { CirclePause, CirclePlay, Pencil, Trash2, Undo2 } from "lucide-react";
import { useApp } from "../app/context";
import { keys } from "../app/queries";
import { errorText } from "../app/states";
import type { Tenant } from "../lib/types";
import { Button, Field, FormDialog, Input, useToast, type DialogProps } from "../ui";
import { tenantsChanged, useOperatorApi } from "./api";

type Action = "rename" | "suspend" | "resume" | "delete" | "restore";

const done: Record<Action, string> = {
  rename: "Organisation renamed",
  suspend: "Organisation suspended",
  resume: "Organisation resumed",
  delete: "Organisation deleted; it can be restored until the purge date",
  restore: "Organisation restored",
};

const atOnce = (a: Action) => a === "suspend" || a === "resume";

type RowActions = { label: string; icon: ReactNode; danger?: boolean; onSelect: () => void }[];

/** The page header's buttons for a tenant, and their dialogs. Nothing while the record is not there. */
export function useTenantActions(t: Tenant | undefined): { primary: ReactNode; secondary: RowActions | undefined; dialogs: ReactNode } {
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
    mutationFn: ({ action, tenant }: { action: Action; tenant: Tenant }) => {
      switch (action) {
        case "rename":
          return ep.renameTenant(tenant.id, text.trim(), tenant.version);
        case "suspend":
          return api.suspend(tenant.id, text.trim());
        case "resume":
          return api.resume(tenant.id);
        case "delete":
          return api.remove(tenant.id, grace.trim(), text.trim(), tenant.version);
        case "restore":
          return api.restore(tenant.id);
      }
    },
    onMutate: async ({ action, tenant }) => {
      if (!atOnce(action)) return;
      await qc.cancelQueries({ queryKey: keys.tenant(tenant.id), exact: true });
      qc.setQueryData<Tenant>(keys.tenant(tenant.id), {
        ...tenant,
        status: action === "suspend" ? "suspended" : "active",
        status_reason: action === "suspend" ? text.trim() : undefined,
      });
      return tenant;
    },
    onSuccess: (after, { action, tenant }) => {
      qc.setQueryData(keys.tenant(tenant.id), after);
      void tenantsChanged(qc);
      void qc.invalidateQueries({ queryKey: keys.tenants });
      setDialog(null);
      toast.success(done[action]);
    },
    onError: (e, { action, tenant }, before) => {
      if (before) {
        qc.setQueryData(keys.tenant(tenant.id), before);
        toast.error(`Couldn't ${action} ${tenant.name}`, errorText(e));
      }
      // someone else changed it: show what it is now, so that trying again works
      void qc.invalidateQueries({ queryKey: keys.tenant(tenant.id), exact: true });
    },
  });
  if (!t || t.status === "deleting" || t.status === "deleted") return { primary: null, secondary: undefined, dialogs: null };

  const graceOk = grace.trim() === "" || (/^\d{1,3}$/.test(grace.trim()) && Number(grace) <= 365);
  const ready =
    dialog === "resume" || dialog === "restore" || (dialog === "delete" ? slug.trim() === t.slug && graceOk : !!text.trim());
  const submit = () => {
    if (!dialog || !ready) return;
    if (atOnce(dialog)) setDialog(null);
    change.mutate({ action: dialog, tenant: t });
  };
  const error = change.error && change.variables && !atOnce(change.variables.action) ? errorText(change.error) : undefined;
  const form = (action: Action, rest: Omit<DialogProps, "open" | "onClose" | "onSubmit" | "footer" | "children" | "variant" | "bare">) => ({
    ...rest,
    open: dialog === action,
    onClose: () => setDialog(null),
    onSubmit: submit,
    loading: change.isPending && !atOnce(action),
    disabled: dialog === action && !ready,
    error: dialog === action ? error : undefined,
  });

  const secondary: RowActions = [{ label: "Rename", icon: <Pencil aria-hidden className="size-3.5" />, onSelect: () => open("rename", t.name) }];
  if (t.status === "active" || t.status === "suspended") secondary.push({ label: "Delete", danger: true, icon: <Trash2 aria-hidden className="size-3.5" />, onSelect: () => open("delete") });
  const primary =
    t.status === "pending_deletion" ? (
      <Button variant="primary" icon={<Undo2 className="size-3.5" />} onClick={() => open("restore")}>
        Restore
      </Button>
    ) : t.status === "active" ? (
      <Button icon={<CirclePause className="size-3.5" />} onClick={() => open("suspend")}>
        Suspend
      </Button>
    ) : t.status === "suspended" ? (
      <Button variant="primary" icon={<CirclePlay className="size-3.5" />} onClick={() => open("resume")}>
        Resume
      </Button>
    ) : null;

  const dialogs = (
    <>
      <FormDialog {...form("rename", { title: "Rename organisation" })} submitLabel="Save">
        <Field label="Name">{(id) => <Input id={id} value={text} onChange={(e) => setText(e.target.value)} autoFocus maxLength={200} />}</Field>
      </FormDialog>
      <FormDialog
        {...form("suspend", { title: `Suspend ${t.name}?`, description: "Its members cannot sign in to it or use its API until you resume it. No data is removed." })}
        submitLabel="Suspend organisation"
        danger
      >
        <Field label="Reason" hint="Kept with the organisation and in its audit log; operators see it here.">
          {(id) => <Input id={id} value={text} onChange={(e) => setText(e.target.value)} autoFocus />}
        </Field>
      </FormDialog>
      <FormDialog {...form("resume", { title: `Resume ${t.name}?`, description: "Its members can sign in to it and use it again." })} submitLabel="Resume organisation">
        {null}
      </FormDialog>
      <FormDialog
        {...form("delete", {
          title: `Delete ${t.name}?`,
          description: "Its members lose access at once. It can be restored until the purge date; after that its data is deleted in every app and cannot be recovered.",
        })}
        submitLabel="Delete organisation"
        danger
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
        <Field label={`Type ${t.slug} to confirm`}>
          {(id) => <Input id={id} value={slug} onChange={(e) => setSlug(e.target.value)} autoComplete="off" spellCheck={false} />}
        </Field>
      </FormDialog>
      <FormDialog
        {...form("restore", { title: `Restore ${t.name}?`, description: "The deletion is called off, and it returns to the status it had before: a suspended organisation stays suspended." })}
        submitLabel="Restore organisation"
      >
        {null}
      </FormDialog>
    </>
  );
  return { primary, secondary, dialogs };
}
