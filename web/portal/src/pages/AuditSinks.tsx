// SPDX-License-Identifier: Apache-2.0
// Streaming destinations of the audit log (spec §13.3): maturad POSTs each new event to them, and says how it went.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Copy, Plus, Radio } from "lucide-react";
import { useApp } from "../app/context";
import { keys, useCurrentTenant } from "../app/queries";
import { QueryView, errorText, formatDateTime } from "../app/states";
import type { AuditSink } from "../lib/types";
import { Badge, Button, ConfirmDialog, Dialog, EmptyState, Field, Input, Table, Td, Th, THead, Tr, useToast, type Tone } from "../ui";

const state: Record<AuditSink["status"], { label: string; tone: Tone }> = {
  active: { label: "active", tone: "success" },
  failing: { label: "failing", tone: "danger" },
  disabled: { label: "paused", tone: "neutral" },
};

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
  const sinks = useQuery({ queryKey: keys.auditSinks(tid), queryFn: () => ep.auditSinks(tid), refetchInterval: 5_000 });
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
    onSuccess: (s) => toast.success(s.status === "disabled" ? "Delivery paused" : "Delivery resumed"),
    onError: (e) => toast.error("Couldn't change the destination", errorText(e)),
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
  return (
    <>
      <p className="mb-3 text-[13px] text-fg-muted">
        Each new event is sent to every destination, in order, as signed HTTPS requests. Nothing is skipped: a destination that refuses is retried until it accepts.
      </p>
      <QueryView query={sinks} forbidden="see streaming destinations" rows={2}>
        {(list) => (
          <div className="flex flex-col gap-3">
            {list.length === 0 ? (
              <EmptyState icon={<Radio />} title="No destinations">
                Send the log to your SIEM or log store as it happens.
              </EmptyState>
            ) : (
              <Table>
                <THead>
                  <tr>
                    <Th>Destination</Th>
                    <Th>State</Th>
                    <Th className="hidden md:table-cell">Last result</Th>
                    <Th className="w-40" aria-label="Actions" />
                  </tr>
                </THead>
                <tbody>
                  {list.map((s) => (
                    <Tr key={s.id}>
                      <Td className="max-w-xs py-2 font-mono text-xs break-all">{s.url}</Td>
                      <Td>
                        <Badge tone={state[s.status].tone}>{state[s.status].label}</Badge>
                      </Td>
                      <Td className="hidden py-2 text-xs text-fg-muted md:table-cell">
                        <LastResult sink={s} />
                      </Td>
                      <Td className="text-right whitespace-nowrap">
                        {canManage ? (
                          <>
                            <Button size="sm" variant="ghost" disabled={change.isPending} onClick={() => change.mutate({ id: s.id, status: s.status === "disabled" ? "active" : "disabled" })}>
                              {s.status === "disabled" ? "Resume" : "Pause"}
                            </Button>
                            {s.status === "failing" ? (
                              <Button size="sm" variant="ghost" disabled={change.isPending} onClick={() => change.mutate({ id: s.id, status: "active" })}>
                                Retry now
                              </Button>
                            ) : null}
                            <Button size="sm" variant="ghost" onClick={() => setRemoving(s)}>
                              Delete
                            </Button>
                          </>
                        ) : null}
                      </Td>
                    </Tr>
                  ))}
                </tbody>
              </Table>
            )}
            {canManage ? (
              <div>
                <Button icon={<Plus className="size-3.5" />} onClick={start}>
                  Add destination
                </Button>
              </div>
            ) : null}
          </div>
        )}
      </QueryView>
      <Dialog
        open={url !== null}
        onClose={() => setUrl(null)}
        title="Add a streaming destination"
        description="An HTTPS address that accepts the events and answers 2xx."
        onSubmit={() => url?.trim() && add.mutate()}
        footer={
          <>
            <Button onClick={() => setUrl(null)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={add.isPending} disabled={!url?.trim()}>
              Add
            </Button>
          </>
        }
      >
        <Field label="URL" error={add.error ? errorText(add.error) : undefined}>
          {(id) => <Input id={id} autoFocus placeholder="https://siem.acme.com/matura" value={url ?? ""} onChange={(e) => setUrl(e.target.value)} />}
        </Field>
        <label className="flex items-center gap-2 text-[13px] text-fg">
          <input type="checkbox" checked={backfill} onChange={(e) => setBackfill(e.target.checked)} />
          Also send the events recorded so far
        </label>
      </Dialog>
      <Dialog
        open={created !== null}
        onClose={() => setCreated(null)}
        backdropClose={false}
        title="Copy the signing secret"
        description="Your receiver checks each request's Matura-Signature with it. It is shown only now."
        footer={<Button onClick={() => setCreated(null)}>Done</Button>}
      >
        <div className="flex items-center gap-2">
          <Input readOnly aria-label="Signing secret" value={created?.secret ?? ""} className="font-mono" onFocus={(e) => e.target.select()} />
          <Button aria-label="Copy secret" icon={<Copy className="size-3.5" />} onClick={() => void navigator.clipboard?.writeText(created?.secret ?? "").then(() => toast.success("Secret copied"))} />
        </div>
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
