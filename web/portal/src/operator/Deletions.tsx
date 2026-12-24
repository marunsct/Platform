// SPDX-License-Identifier: Apache-2.0
// Organisations that are being deleted: which app and service each still waits for, since when and who must act, what
// Matura's own count of the app's rows found, and an operator's word that an app's data is gone, for an app that cannot
// say so itself. Where Matura counts and the count disagrees, the deletion is held and the word is given on purpose.
import { lazy, Suspense, useState } from "react";
import { Link } from "@tanstack/react-router";
import { keepPreviousData, useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Trash2 } from "lucide-react";
import { useApp } from "../app/context";
import { queries } from "../app/queries";
import { ErrorState, PageHeader, QueryView, errorText, relative } from "../app/states";
import { ApiError } from "../lib/api";
import { bindingKeys, checkSentence, waitingWho, type Binding } from "../lib/bindings";
import { Badge, Button, ConfirmDialog, DataTable, EmptyState, Field, InfiniteList, Section, StatusBadge, TableSkeleton, Textarea, useToast } from "../ui";
import { auditChanged, operatorKeys, tenantsChanged, useOperatorApi, type TenantSummary } from "./api";

// the list of held deletions is a chunk of its own
const HeldDeletions = lazy(() => import("./HeldDeletions"));

interface Pending {
  tenant: TenantSummary;
  binding: Binding;
  app: string; // slug
  appName: string;
}

/** Matura counted rows: the dialog then says what, and asks for a reason. */
const dataHeld = (e: Error): e is ApiError => e instanceof ApiError && e.code === "data-held";

function Waiting({ tenant }: { tenant: TenantSummary }) {
  const { ep } = useApp();
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const bindings = useQuery(queries.bindings(ep, tenant.id));
  const apps = useQuery(queries.apps(ep));
  const [confirming, setConfirming] = useState<Pending | null>(null);
  // Matura counted rows (or could not count) and refuses the plain word: what it counted, and the reason to override
  const [held, setHeld] = useState("");
  const [reason, setReason] = useState("");
  const [reasonError, setReasonError] = useState("");
  const close = () => {
    setConfirming(null);
    setHeld("");
    setReason("");
    setReasonError("");
  };
  const confirm = useMutation({
    mutationFn: (p: Pending) => api.confirmDataDeleted(p.tenant.id, p.app, p.binding.service, held ? { override_hold: true, reason: reason.trim() } : undefined),
    onSuccess: (r, p) => {
      void qc.invalidateQueries({ queryKey: bindingKeys.tenant(p.tenant.id) });
      void tenantsChanged(qc);
      void auditChanged(qc);
      close();
      // Matura had no recent count: it is making one, and the word is given again when it has
      if (typeof r === "object" && r !== null && "run" in r) toast.success("Matura is counting", `${p.appName}: ask again in a minute, when the count has finished.`);
      else toast.success("Recorded as deleted", `${p.appName}, service ${p.binding.service}`);
    },
    onError: (e, p) => {
      void qc.invalidateQueries({ queryKey: bindingKeys.tenant(tenant.id) });
      // the dialog says why, unless it was left meanwhile
      if (confirming !== p) return toast.error("Not recorded as deleted", `${p.appName}: ${errorText(e)}`);
      if (dataHeld(e)) setHeld(e.detail);
    },
  });
  const submit = () => {
    if (!confirming) return;
    if (held && reason.trim().length < 10) return setReasonError("Give a reason of at least 10 characters: it is recorded with what was counted.");
    setReasonError("");
    confirm.mutate(confirming);
  };
  const app = (b: Binding) => apps.data?.find((a) => a.id === b.app_id);
  // an operator asks Matura to count the organisation's rows in the app's database now, with the registered login
  const [counting, setCounting] = useState("");
  const count = (b: Binding, slug: string, name: string) => {
    setCounting(b.id);
    api
      .queueDataRun(tenant.id, slug, b.service, "check")
      .then(() => toast.success("Count queued", `${name}: Matura counts within a minute. The result appears here.`))
      .catch((e) => toast.error("Couldn't queue the count", errorText(e)))
      .finally(() => {
        setCounting("");
        void qc.invalidateQueries({ queryKey: bindingKeys.tenant(tenant.id) });
        void qc.invalidateQueries({ queryKey: operatorKeys.heldRuns });
      });
  };
  return (
    <Section title={tenant.name} label={`Deletion of ${tenant.name}`}>
      <p className="mb-2 text-body text-fg-muted">
        <Link to="/operator/tenants/$tenantId" params={{ tenantId: tenant.id }} className="font-mono text-accent-text hover:underline">
          {tenant.slug}
        </Link>
        , deleting since {relative(tenant.updated_at)}. It is gone for good when every service below is deleted.
      </p>
      <QueryView query={bindings} rows={2}>
        {(list) => (
          <DataTable
            label={`Services of ${tenant.name}`}
            rows={list}
            rowKey={(b) => b.id}
            empty={<EmptyState icon={<Trash2 />} title="No services" />}
            columns={[
              {
                id: "app",
                header: "App and service",
                priority: 1,
                cell: (b) => (
                  <div className="py-1">
                    <div className="font-medium text-fg">{app(b)?.name ?? b.app_id.slice(0, 8)}</div>
                    <div className="text-caption font-normal text-fg-muted">
                      {b.service} ({b.kind}), managed by {b.manager === "app" ? "the app" : "the platform"}
                    </div>
                  </div>
                ),
              },
              { id: "state", header: "State", cell: (b) => <StatusBadge kind="binding" status={b.state} label={b.state} /> },
              {
                id: "since",
                header: "Waiting since",
                className: "text-fg-muted",
                cell: (b) => (b.waiting_since && b.state !== "deleted" ? relative(b.waiting_since) : "—"),
              },
              {
                id: "who",
                header: "Who must act",
                cell: (b) => (
                  <div className="max-w-sm py-1 text-small break-words">
                    {b.waiting_for ? <span className="font-medium text-fg">{waitingWho(b)}</span> : <span className="text-fg-muted">no one</span>}
                    {b.waiting ? <div className="text-fg-muted">{b.waiting}</div> : null}
                  </div>
                ),
              },
              {
                id: "count",
                header: "Matura's count",
                cell: (b) =>
                  b.data_check ? (
                    <div className="max-w-xs py-1 text-small break-words">
                      <Badge tone={b.data_check.result === "verified" ? "success" : b.data_check.overridden || b.data_check.kind === "vouch" ? "warning" : b.data_check.kind === "plan" ? "neutral" : "danger"}>
                        {b.data_check.kind === "plan" ? "counted" : b.data_check.kind === "vouch" ? "operator's word" : b.data_check.result.replace("_", " ")}
                      </Badge>
                      <div className="mt-1 text-fg-muted">
                        {checkSentence(b.data_check)}
                        {b.data_check.finished_at ? ` ${relative(b.data_check.finished_at)}.` : ""}
                      </div>
                    </div>
                  ) : b.manager === "app" ? (
                    <span className="text-small text-fg-muted">not checked</span>
                  ) : (
                    "—"
                  ),
              },
              {
                id: "act",
                header: "",
                align: "right",
                cell: (b) =>
                  b.state === "retiring" && app(b) ? (
                    <div className="flex flex-wrap justify-end gap-1">
                      {b.manager === "app" ? (
                        <Button size="sm" variant="ghost" loading={counting === b.id} onClick={() => count(b, app(b)!.slug, app(b)!.name)} aria-label={`Count ${app(b)!.name}'s rows now`}>
                          Count now
                        </Button>
                      ) : null}
                      <Button size="sm" onClick={() => {
                          confirm.reset();
                          setConfirming({ tenant, binding: b, app: app(b)!.slug, appName: app(b)!.name });
                        }}>
                        Confirm data is gone
                      </Button>
                    </div>
                  ) : null,
              },
            ]}
          />
        )}
      </QueryView>
      <ConfirmDialog
        open={!!confirming}
        onClose={close}
        onConfirm={submit}
        loading={confirm.isPending}
        danger
        title={confirming ? `Confirm that ${confirming.appName} no longer holds data of ${tenant.name}?` : ""}
        description={
          confirming
            ? held
              ? `${held} You can still confirm the deletion, on purpose.`
              : `You are telling Matura that the service ${confirming.binding.service} of ${confirming.appName} holds no data of ${tenant.name} any more. Matura cannot check this unless a check login is registered for the service; where one is, Matura counts first. Where Matura deletes the data itself and has not finished, it asks you for a reason.`
            : ""
        }
        confirmLabel={held ? "Confirm anyway" : "I confirm the data is gone"}
        error={confirm.error && !dataHeld(confirm.error) ? errorText(confirm.error) : null}
        confirmText={held ? tenant.slug : undefined}
        consequences={[
          "The service is recorded as deleted, and for storage Matura manages it is dropped.",
          "When every service is deleted, the organisation is finished and cannot be restored.",
          held ? "The reason and what Matura counted are recorded with your name in the organisation's and the installation's audit logs." : "Your name is recorded in the organisation's and the installation's audit logs.",
        ]}
      >
        {held ? (
          <Field label="Why confirm while rows are counted" hint="10 to 500 characters. The customer sees that you confirmed it, not your reason." error={reasonError}>
            {(id) => <Textarea id={id} rows={3} maxLength={500} value={reason} onChange={(e) => setReason(e.target.value)} />}
          </Field>
        ) : null}
      </ConfirmDialog>
    </Section>
  );
}

export function DeletionsPage() {
  const api = useOperatorApi();
  const list = useInfiniteQuery({
    queryKey: operatorKeys.tenants("", "deleting"),
    initialPageParam: "",
    queryFn: ({ pageParam }) => api.tenants({ q: "", status: "deleting", cursor: pageParam }),
    getNextPageParam: (p) => p.next_cursor || undefined,
    placeholderData: keepPreviousData,
  });
  return (
    <>
      <PageHeader
        title="Deletions"
        description="Organisations that are being deleted and the services they still wait for. Where an app's data map says that Matura deletes, Matura deletes the organisation's rows itself and finishes after it counts none. Otherwise the app, or the agent beside it, deletes and says so, and Matura counts afterwards where a check login is registered. If neither can finish, you can confirm that the data is gone."
      />
      <div className="mb-6">
        <Suspense fallback={null}>
          <HeldDeletions />
        </Suspense>
      </div>
      <InfiniteList
        query={list}
        items={(d) => d.pages.flatMap((p) => p.items)}
        skeleton={<TableSkeleton columns={["Organisation"]} />}
        renderError={(error, retry) => <ErrorState error={error} onRetry={retry} />}
        empty={<EmptyState icon={<Trash2 />} title="No organisation is waiting to be deleted" />}
      >
        {(tenants) => (
          <div className="flex flex-col gap-4">
            {tenants.map((t) => (
              <Waiting key={t.id} tenant={t} />
            ))}
          </div>
        )}
      </InfiniteList>
    </>
  );
}
