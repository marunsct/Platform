// SPDX-License-Identifier: Apache-2.0
// Where maturad POSTs an app's events (spec §8): add, test, pause, resume, restart a failed one, delete.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Webhook as WebhookIcon } from "lucide-react";
import { optimisticList } from "../app/optimistic";
import { QueryView, errorText, formatDateTime } from "../app/states";
import { Button, Card, ConfirmDialog, EmptyState, Field, FormDialog, Input, OnceDialog, Section, StatusBadge, useToast, type Once } from "../ui";
import { auditChanged, operatorKeys, useOperatorApi, type Webhook, type WebhookTest } from "./api";

// delivery goes on by itself: looked at often while one is failing, now and then otherwise
const FAILING_MS = 5_000;
const CALM_MS = 30_000;

function tested(r: WebhookTest): string {
  if (r.ok) return `Test delivered: the receiver answered ${r.status}.`;
  return `Test failed${r.status ? ` with ${r.status}` : ""}: ${r.error ?? "no answer"}`;
}

const SIGNING_HINT = "The receiver verifies each delivery with it (MATURA_WEBHOOK_SECRET in the SDKs).";

function Endpoint({ slug, name, hook: h, onSecret }: { slug: string; name: string; hook: Webhook; onSecret: (o: Once) => void }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [asking, setAsking] = useState<"restart" | "delete" | "rotate" | null>(null);
  const refresh = () => qc.invalidateQueries({ queryKey: operatorKeys.webhooks(slug) });
  const settled = () => {
    setAsking(null);
    return Promise.all([refresh(), auditChanged(qc)]);
  };
  const fail = (what: string) => (e: unknown) => toast.error(`Couldn't ${what}`, errorText(e));
  const set = useMutation({
    mutationFn: (status: "active" | "disabled") => api.setWebhookStatus(slug, h.id, status),
    onMutate: (status) => optimisticList<Webhook>(qc, operatorKeys.webhooks(slug), { update: (w) => (w.id === h.id ? { ...w, status } : w) }),
    onSuccess: (w) => toast.success(w.status === "disabled" ? "Webhook disabled" : "Webhook enabled"),
    onError: (e, status, rollback) => {
      rollback?.();
      fail(status === "disabled" ? "disable the webhook" : "enable the webhook")(e);
    },
    onSettled: settled,
  });
  const test = useMutation({ mutationFn: () => api.testWebhook(slug, h.id), onError: fail("test the webhook"), onSettled: refresh });
  const restart = useMutation({
    mutationFn: () => api.restartWebhook(slug, h.id),
    onSuccess: ({ skipped: s }) =>
      toast.success(
        "Delivery restarted",
        s.history_pruned ? "Events were skipped, some of them already pruned: have the app take a snapshot." : `${s.retained_events} of the app's events were skipped.`,
      ),
    onError: fail("restart delivery"),
    onSettled: settled,
  });
  const rotate = useMutation({
    mutationFn: () => api.rotateWebhookSecret(slug, h.id),
    onSuccess: (w) =>
      onSecret({ title: "New webhook signing secret", label: "Signing secret", value: w.secret ?? "", hint: `${SIGNING_HINT} The one it replaces goes on signing for a day, so the receiver can change over.` }),
    onError: fail("rotate the signing secret"),
    onSettled: settled,
  });
  const remove = useMutation({
    mutationFn: () => api.deleteWebhook(slug, h.id),
    onSuccess: () => toast.success("Webhook deleted"),
    onError: fail("delete the webhook"),
    onSettled: settled,
  });
  return (
    <Card>
      <div role="group" aria-label={h.url} className="flex flex-col gap-2 p-4">
        <div className="flex flex-wrap items-center gap-2">
          <span className="min-w-0 flex-1 font-mono text-small break-all text-fg">{h.url}</span>
          <StatusBadge kind="webhook" status={h.status} />
        </div>
        <p className="text-small text-fg-muted">
          {h.delivered} delivered, {h.dropped} dropped
        </p>
        {h.failed_reason ? (
          <p className="text-small text-danger">
            Stopped{h.failed_at ? ` ${formatDateTime(h.failed_at)}` : ""}: {h.failed_reason}
          </p>
        ) : null}
        {h.last_error ? (
          <p className="text-small text-danger">
            Last error: {h.last_error}
            {h.status === "failing" ? `; next attempt ${formatDateTime(h.next_attempt_at)}` : ""}
          </p>
        ) : null}
        {test.data ? (
          <p role="status" className={`text-small ${test.data.ok ? "text-success" : "text-danger"}`}>
            {tested(test.data)}
          </p>
        ) : null}
        <div className="flex flex-wrap gap-2">
          <Button size="sm" loading={test.isPending} onClick={() => test.mutate()}>
            Test
          </Button>
          {h.status === "disabled" || h.status === "failed" ? (
            <Button size="sm" disabled={set.isPending} onClick={() => set.mutate("active")}>
              {h.status === "failed" ? "Resume" : "Enable"}
            </Button>
          ) : (
            <Button size="sm" disabled={set.isPending} onClick={() => set.mutate("disabled")}>
              Disable
            </Button>
          )}
          {h.status === "failed" ? (
            <Button size="sm" onClick={() => setAsking("restart")}>
              Restart
            </Button>
          ) : null}
          <Button size="sm" onClick={() => setAsking("rotate")}>
            Rotate secret
          </Button>
          <Button size="sm" variant="danger-ghost" onClick={() => setAsking("delete")}>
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
        open={asking === "rotate"}
        onClose={() => setAsking(null)}
        onConfirm={() => rotate.mutate()}
        loading={rotate.isPending}
        title="Give this webhook a new signing secret?"
        description="The new secret is shown once. The old one goes on signing for a day, so the receiver can change over without refusing an event."
        confirmLabel="Rotate"
      />
      <ConfirmDialog
        open={asking === "delete"}
        onClose={() => setAsking(null)}
        onConfirm={() => remove.mutate()}
        loading={remove.isPending}
        danger
        title="Delete this webhook?"
        description={`${name} gets no more events at ${h.url}.`}
        confirmLabel="Delete"
      />
    </Card>
  );
}

export function AppWebhooks({ slug, name }: { slug: string; name: string }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const [url, setUrl] = useState<string | null>(null);
  const [once, setOnce] = useState<Once | null>(null);
  const hooks = useQuery({
    queryKey: operatorKeys.webhooks(slug),
    queryFn: () => api.webhooks(slug),
    refetchInterval: (q) => (q.state.data?.some((w) => w.status === "failing") ? FAILING_MS : CALM_MS),
  });
  const add = useMutation({
    mutationFn: async (target: string) => {
      const w = await api.createWebhook(slug, target);
      setOnce({ title: "Webhook signing key", label: "Signing key", value: w.secret ?? "", hint: SIGNING_HINT });
    },
    onSuccess: () => setUrl(null),
    onSettled: () => Promise.all([qc.invalidateQueries({ queryKey: operatorKeys.webhooks(slug) }), auditChanged(qc)]),
  });
  const start = () => {
    add.reset();
    setUrl("");
  };
  return (
    <Section
      title="Webhooks"
      label="Webhooks"
      action={
        <Button size="sm" icon={<Plus className="size-3.5" />} onClick={start}>
          Add webhook
        </Button>
      }
    >
      <QueryView query={hooks} rows={2}>
        {(list) =>
          list.length === 0 ? (
            <EmptyState icon={<WebhookIcon />} title="No webhooks">
              Without one, the app reads its change feed itself.
            </EmptyState>
          ) : (
            <div className="flex flex-col gap-3">
              {list.map((h) => (
                <Endpoint key={h.id} slug={slug} name={name} hook={h} onSecret={setOnce} />
              ))}
            </div>
          )
        }
      </QueryView>
      <FormDialog
        open={url !== null}
        onClose={() => setUrl(null)}
        title={`Add a webhook for ${name}`}
        description="It receives events from now on, not those already past."
        submitLabel="Add webhook"
        loading={add.isPending}
        disabled={!url?.trim()}
        onSubmit={() => url && add.mutate(url.trim())}
        error={add.error ? errorText(add.error) : undefined}
      >
        <Field label="Address" hint="An https:// URL of the app's webhook receiver.">
          {(id) => <Input id={id} autoFocus type="url" value={url ?? ""} onChange={(e) => setUrl(e.target.value)} placeholder="https://notes.example.com/matura/events" />}
        </Field>
      </FormDialog>
      <OnceDialog secret={once} onClose={() => setOnce(null)} />
    </Section>
  );
}
