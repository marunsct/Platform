// SPDX-License-Identifier: Apache-2.0
// Streaming destinations of the audit log (spec §13.3): maturad POSTs each new event to them, and says how it went.
import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Radio } from "lucide-react";
import { useCommand } from "../app/commands";
import { useApp } from "../app/context";
import { optimisticList } from "../app/optimistic";
import { keys, useCurrentTenant } from "../app/queries";
import { QueryView, errorText, formatDateTime } from "../app/states";
import type { AuditSink } from "../lib/types";
import { Button, Checkbox, ConfirmDialog, CopyField, DataTable, Dialog, EmptyState, Field, FormDialog, Input, StatusBadge, useToast } from "../ui";

const BUSY_MS = 5_000;
const QUIET_MS = 30_000;
/** A destination this young may be about to try for the first time, or to start on the events recorded so far. */
const NEW_MS = 120_000;

/**
 * How soon to look at the destinations again: soon while one is failing, new, or working through events (its place in
 * the log moved since the last look), else now and then.
 */
export function sinkInterval(list: AuditSink[] | undefined, moved: boolean, now = Date.now()): number {
  const busy = list?.some((s) => s.status === "failing" || (s.status === "active" && (!!s.last_error || now - Date.parse(s.created_at) < NEW_MS)));
  return busy || moved ? BUSY_MS : QUIET_MS;
}

function LastResult({ sink: s }: { sink: AuditSink }) {
  if (s.last_error) {
    return (
      <>
        <div className="text-danger">{s.last_error}</div>
        {s.status === "failing" ? (
          <div>
            {s.attempts} failed attempt{s.attempts === 1 ? "" : "s"}; next {formatDateTime(s.next_attempt_at)}
          </div>
        ) : null}
      </>
    );
  }
  return <div>{s.delivered ? `${s.delivered} event${s.delivered === 1 ? "" : "s"} delivered, up to number ${s.cursor}` : "nothing delivered yet"}</div>;
}

export function AuditSinks({ tid }: { tid: string }) {
  const { ep } = useApp();
  const { canManage } = useCurrentTenant();
  const qc = useQueryClient();
  const toast = useToast();
  const [url, setUrl] = useState<string | null>(null);
  const [backfill, setBackfill] = useState(false);
  const [created, setCreated] = useState<AuditSink | null>(null);
  const [removing, setRemoving] = useState<AuditSink | null>(null);
  // delivery goes on by itself: look again while this is on screen
  const moved = useRef(false);
  const sinks = useQuery({
    queryKey: keys.auditSinks(tid),
    queryFn: async () => {
      const before = qc.getQueryData<AuditSink[]>(keys.auditSinks(tid));
      const list = await ep.auditSinks(tid);
      moved.current = list.some((s) => before?.some((b) => b.id === s.id && b.cursor !== s.cursor));
      return list;
    },
    refetchInterval: (q) => sinkInterval(q.state.data, moved.current),
  });
  const refresh = () => qc.invalidateQueries({ queryKey: keys.auditSinks(tid) });
  const add = useMutation({
    mutationFn: () => ep.createAuditSink(tid, url!.trim(), backfill),
    onSuccess: (s) => {
      setUrl(null);
      setCreated(s);
    },
    onSettled: refresh, // it may have been made though the reply was lost
  });
  const change = useMutation({
    mutationFn: ({ id, status }: { id: string; status: "active" | "disabled" }) => ep.setAuditSinkStatus(tid, id, status),
    onMutate: ({ id, status }) => optimisticList<AuditSink>(qc, keys.auditSinks(tid), { update: (s) => (s.id === id ? { ...s, status } : s) }),
    onSuccess: (s) => toast.success(s.status === "disabled" ? "Delivery paused" : "Delivery resumed"),
    onError: (e, _v, rollback) => {
      rollback?.();
      toast.error("Couldn't change the destination", errorText(e));
    },
    onSettled: refresh,
  });
  const remove = useMutation({
    mutationFn: (id: string) => ep.deleteAuditSink(tid, id),
    onSuccess: () => toast.success("Destination deleted"),
    onError: (e) => toast.error("Couldn't delete", errorText(e)),
    onSettled: () => {
      setRemoving(null);
      return refresh();
    },
  });
  const start = () => {
    add.reset();
    setBackfill(false);
    setUrl("");
  };
  useCommand({ id: "audit.destination.add", label: "Add destination", run: start, when: canManage });
  return (
    <>
      <p className="mb-3 text-body text-fg-muted">
        Each new event is sent to every destination, in order, as signed HTTPS requests. Nothing is skipped: a destination that refuses is retried until it accepts.
      </p>
      <QueryView query={sinks} forbidden="see streaming destinations" rows={2}>
        {(list) => (
          <div className="flex flex-col gap-3">
            <DataTable
              label="Streaming destinations"
              rows={list}
              rowKey={(s) => s.id}
              rowName={(s) => s.url}
              empty={
                <EmptyState icon={<Radio />} title="No destinations" ask="empty">
                  Send the log to your SIEM or log store as it happens.
                </EmptyState>
              }
              columns={[
                { id: "url", header: "Destination", priority: 1, className: "sm:max-w-xs", cell: (s) => <span className="min-w-0 py-2 font-mono text-small break-all">{s.url}</span> },
                { id: "state", header: "State", cell: (s) => <StatusBadge kind="webhook" status={s.status} label={s.status === "disabled" ? "paused" : s.status} /> },
                {
                  id: "result",
                  header: "Last result",
                  cell: (s) => (
                    <div className="min-w-0 py-2 text-small break-words text-fg-muted">
                      <LastResult sink={s} />
                    </div>
                  ),
                },
              ]}
              inlineActions={3}
              actions={
                canManage
                  ? (s) => [
                      { label: s.status === "disabled" ? "Resume" : "Pause", disabled: change.isPending, onSelect: () => change.mutate({ id: s.id, status: s.status === "disabled" ? "active" : "disabled" }) },
                      ...(s.status === "failing" ? [{ label: "Retry now", disabled: change.isPending, onSelect: () => change.mutate({ id: s.id, status: "active" }) }] : []),
                      { label: "Delete", danger: true, onSelect: () => setRemoving(s) },
                    ]
                  : undefined
              }
            />
            {canManage ? (
              <div>
                <Button icon={<Plus aria-hidden className="size-3.5" />} onClick={start}>
                  Add destination
                </Button>
              </div>
            ) : null}
          </div>
        )}
      </QueryView>
      <FormDialog
        open={url !== null}
        onClose={() => setUrl(null)}
        title="Add a streaming destination"
        description="An HTTPS address that accepts the events and answers 2xx."
        onSubmit={() => add.mutate()}
        submitLabel="Add"
        loading={add.isPending}
        disabled={!url?.trim()}
        error={add.error ? errorText(add.error) : null}
        fields={{ url: /./ }}
      >
        {(errors) => (
          <>
            <Field label="URL" error={errors.url}>
              {(id) => <Input id={id} autoFocus placeholder="https://siem.acme.com/matura" value={url ?? ""} onChange={(e) => setUrl(e.target.value)} />}
            </Field>
            <Checkbox label="Also send the events recorded so far" checked={backfill} onChange={(e) => setBackfill(e.target.checked)} />
          </>
        )}
      </FormDialog>
      <Dialog
        open={created !== null}
        onClose={() => setCreated(null)}
        backdropClose={false}
        title="Copy the signing secret"
        description="Your receiver checks each request's Matura-Signature with it. It is shown only now."
        footer={<Button onClick={() => setCreated(null)}>Done</Button>}
      >
        {created ? <CopyField label="Signing secret" value={created.secret ?? ""} copyLabel="Copy secret" /> : null}
      </Dialog>
      <ConfirmDialog
        open={removing !== null}
        onClose={() => setRemoving(null)}
        onConfirm={() => removing && remove.mutate(removing.id)}
        loading={remove.isPending}
        danger
        title="Delete this destination?"
        description={removing ? `${removing.url} receives no further events, and its place in the log is forgotten.` : ""}
        confirmLabel="Delete"
      />
    </>
  );
}
