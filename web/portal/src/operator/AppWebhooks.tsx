// SPDX-License-Identifier: Apache-2.0
// Where maturad POSTs an app's events (spec §8): add, test, pause, resume, restart a failed one, delete.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Webhook as WebhookIcon } from "lucide-react";
import { Card, QueryView, errorText, formatDateTime } from "../app/states";
import type { App } from "../lib/types";
import { Badge, Button, ConfirmDialog, Dialog, EmptyState, Field, Input, useToast, type Tone } from "../ui";
import { operatorKeys, useOperatorApi, type Webhook, type WebhookTest } from "./api";
import { OnceDialog, type Once } from "./OnceDialog";

const tones: Record<Webhook["status"], Tone> = { active: "success", failing: "warning", failed: "danger", disabled: "neutral" };

function tested(r: WebhookTest): string {
  if (r.ok) return `Test delivered: the receiver answered ${r.status}.`;
  return `Test failed${r.status ? ` with ${r.status}` : ""}: ${r.error ?? "no answer"}`;
}

function Endpoint({ app, hook: h }: { app: App; hook: Webhook }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [asking, setAsking] = useState<"restart" | "delete" | null>(null);
  const refresh = () => qc.invalidateQueries({ queryKey: operatorKeys.webhooks(app.slug) });
  const settled = () => {
    setAsking(null);
    return refresh();
  };
  const fail = (e: unknown) => toast.error("Couldn't do that", errorText(e));
  const set = useMutation({
    mutationFn: (status: "active" | "disabled") => api.setWebhookStatus(app.slug, h.id, status),
    onSuccess: (w) => toast.success(w.status === "disabled" ? "Delivery paused" : "Delivery resumed"),
    onError: fail,
    onSettled: settled,
  });
  const test = useMutation({ mutationFn: () => api.testWebhook(app.slug, h.id), onError: fail, onSettled: refresh });
  const restart = useMutation({
    mutationFn: () => api.restartWebhook(app.slug, h.id),
    onSuccess: ({ skipped: s }) =>
      toast.success(
        "Delivery restarted",
        s.history_pruned ? "Events were skipped, some of them already pruned: have the app take a snapshot." : `${s.retained_events} of the app's events were skipped.`,
      ),
    onError: fail,
    onSettled: settled,
  });
  const remove = useMutation({
    mutationFn: () => api.deleteWebhook(app.slug, h.id),
    onSuccess: () => toast.success("Webhook deleted"),
    onError: fail,
    onSettled: settled,
  });
  return (
    <Card>
      <div role="group" aria-label={h.url} className="flex flex-col gap-2 p-4">
        <div className="flex flex-wrap items-center gap-2">
          <span className="min-w-0 flex-1 font-mono text-xs break-all text-fg">{h.url}</span>
          <Badge tone={tones[h.status]}>{h.status}</Badge>
        </div>
        <p className="text-xs text-fg-muted">
          {h.delivered} delivered, {h.dropped} dropped
        </p>
        {h.failed_reason ? (
          <p className="text-xs text-danger">
            Stopped{h.failed_at ? ` ${formatDateTime(h.failed_at)}` : ""}: {h.failed_reason}
          </p>
        ) : null}
        {h.last_error ? (
          <p className="text-xs text-danger">
            Last error: {h.last_error}
            {h.status === "failing" ? `; next attempt ${formatDateTime(h.next_attempt_at)}` : ""}
          </p>
        ) : null}
        {test.data ? (
          <p role="status" className={`text-xs ${test.data.ok ? "text-success" : "text-danger"}`}>
            {tested(test.data)}
          </p>
        ) : null}
        <div className="flex flex-wrap gap-2">
          <Button size="sm" loading={test.isPending} onClick={() => test.mutate()}>
            Test
          </Button>
          {h.status === "disabled" || h.status === "failed" ? (
            <Button size="sm" loading={set.isPending} onClick={() => set.mutate("active")}>
              {h.status === "failed" ? "Resume" : "Enable"}
            </Button>
          ) : (
            <Button size="sm" loading={set.isPending} onClick={() => set.mutate("disabled")}>
              Disable
            </Button>
          )}
          {h.status === "failed" ? (
            <Button size="sm" onClick={() => setAsking("restart")}>
              Restart
            </Button>
          ) : null}
          <Button size="sm" variant="ghost" onClick={() => setAsking("delete")}>
            Delete
          </Button>
        </div>
      </div>
      <ConfirmDialog
        open={asking === "restart"}
        onClose={() => setAsking(null)}
        onConfirm={() => restart.mutate()}
        loading={restart.isPending}
        danger
        title="Restart and skip missed events?"
        description="Delivery starts again at the newest event. Everything the receiver missed is never sent to it; the app catches up from a snapshot. To send what it missed, use Resume instead."
        confirmLabel="Skip and restart"
      />
      <ConfirmDialog
        open={asking === "delete"}
        onClose={() => setAsking(null)}
        onConfirm={() => remove.mutate()}
        loading={remove.isPending}
        danger
        title="Delete this webhook?"
        description={`${app.name} gets no more events at ${h.url}.`}
        confirmLabel="Delete"
      />
    </Card>
  );
}

export function AppWebhooks({ app }: { app: App }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const [url, setUrl] = useState<string | null>(null);
  const [once, setOnce] = useState<Once | null>(null);
  // delivery goes on by itself: look again while this is on screen
  const hooks = useQuery({ queryKey: operatorKeys.webhooks(app.slug), queryFn: () => api.webhooks(app.slug), refetchInterval: 5_000 });
  const add = useMutation({
    mutationFn: async (target: string) => {
      const w = await api.createWebhook(app.slug, target);
      setOnce({ title: "Webhook signing key", label: "Signing key", value: w.secret ?? "", hint: "The receiver verifies each delivery with it (MATURA_WEBHOOK_SECRET in the SDKs)." });
    },
    onSuccess: () => setUrl(null),
    onSettled: () => qc.invalidateQueries({ queryKey: operatorKeys.webhooks(app.slug) }),
  });
  const start = () => {
    add.reset();
    setUrl("");
  };
  return (
    <section aria-label="Webhooks" className="mt-8">
      <div className="mb-3 flex items-center justify-between gap-3">
        <h2 className="text-sm font-semibold text-fg">Webhooks</h2>
        <Button size="sm" icon={<Plus className="size-3.5" />} onClick={start}>
          Add webhook
        </Button>
      </div>
      <QueryView query={hooks} rows={2}>
        {(list) =>
          list.length === 0 ? (
            <EmptyState icon={<WebhookIcon />} title="No webhooks">
              Without one, the app reads its change feed itself.
            </EmptyState>
          ) : (
            <div className="flex flex-col gap-3">
              {list.map((h) => (
                <Endpoint key={h.id} app={app} hook={h} />
              ))}
            </div>
          )
        }
      </QueryView>
      <Dialog
        open={url !== null}
        onClose={() => setUrl(null)}
        title={`Add a webhook for ${app.name}`}
        description="It receives events from now on, not those already past."
        onSubmit={() => url?.trim() && add.mutate(url.trim())}
        footer={
          <>
            <Button onClick={() => setUrl(null)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={add.isPending} disabled={!url?.trim()}>
              Add webhook
            </Button>
          </>
        }
      >
        <Field label="Address" hint="An https:// URL of the app's webhook receiver.">
          {(id) => <Input id={id} autoFocus type="url" value={url ?? ""} onChange={(e) => setUrl(e.target.value)} placeholder="https://notes.example.com/matura/events" />}
        </Field>
        {add.error ? <p className="text-xs text-danger">{errorText(add.error)}</p> : null}
      </Dialog>
      <OnceDialog secret={once} onClose={() => setOnce(null)} />
    </section>
  );
}
