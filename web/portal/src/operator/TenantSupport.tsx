// SPDX-License-Identifier: Apache-2.0
// Support access, the operator's side: where it stands, asking for it, ending it and opening the organisation.
import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { keys, useTenants } from "../app/queries";
import { until, useEndSupport, useOperatorSupport } from "../app/support";
import { LoadingRows, QueryView, errorText, formatDate } from "../app/states";
import type { SupportAccess, Tenant } from "../lib/types";
import { Button, Card, Field, FormDialog, Input, Section, Select, StatusBadge, useToast } from "../ui";
import { auditChanged, useOperatorApi } from "./api";

const DURATIONS = [
  [30, "30 minutes"],
  [60, "1 hour"],
  [120, "2 hours"],
  [240, "4 hours"],
  [480, "8 hours"],
] as const;

function describe(tenant: Tenant, active?: SupportAccess, pending?: SupportAccess, last?: SupportAccess): { status: string; label: string; text: string } {
  if (active) return { status: "active", label: `active until ${until(active.expires_at!)}`, text: "The organisation's pages open for you, read-only." };
  if (pending) {
    const stuck = tenant.status !== "active" ? ` Its owners cannot answer while it is ${tenant.status.replace(/_/g, " ")}.` : "";
    return { status: "pending", label: "pending", text: `Waiting for an owner of the organisation. A request nobody answers lapses after 24 hours.${stuck}` };
  }
  if (tenant.support_access === "off") return { status: "off", label: "off", text: "This organisation does not allow support access." };
  switch (last?.state) {
    case undefined:
      return { status: "none", label: "none", text: "You have not asked for access to this organisation." };
    case "denied":
      return { status: "denied", label: "denied", text: "An owner denied your last request." };
    case "expired":
      return last.starts_at
        ? { status: "expired", label: "expired", text: "Your last access has run out." }
        : { status: "expired", label: "expired", text: "Nobody answered your last request within 24 hours." };
    case "revoked":
      return { status: "revoked", label: "revoked", text: "An owner withdrew your last access." };
    default:
      return { status: "ended", label: "ended", text: "You ended your last access." };
  }
}

function RequestDialog({ tenant, open, onClose }: { tenant: Tenant; open: boolean; onClose: () => void }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [reason, setReason] = useState("");
  const [minutes, setMinutes] = useState(60);
  const request = useMutation({
    mutationFn: () => api.requestSupport(tenant.id, reason.trim(), minutes),
    onSuccess: (a) => {
      void qc.invalidateQueries({ queryKey: keys.operatorSupport(tenant.id) });
      void auditChanged(qc);
      setReason("");
      onClose();
      toast.success(a.state === "active" ? "Support access started" : "Support access requested", a.state === "active" ? undefined : "The owners are told by email.");
    },
    // refused because the setting changed: show it as it is now
    onError: () => void qc.invalidateQueries({ queryKey: keys.tenant(tenant.id) }),
  });
  const close = () => {
    request.reset();
    onClose();
  };
  return (
    <FormDialog
      open={open}
      onClose={close}
      title="Request support access"
      description={`Read-only access to the admin pages of ${tenant.name}. Its owners see your address, the reason and every use.`}
      submitLabel="Send request"
      loading={request.isPending}
      disabled={!reason.trim()}
      onSubmit={() => request.mutate()}
      error={request.error ? errorText(request.error) : undefined}
    >
      <Field label="Reason" hint="For example a ticket number and what you need to look at.">
        {(id) => <Input id={id} value={reason} onChange={(e) => setReason(e.target.value)} autoFocus maxLength={500} />}
      </Field>
      <Field label="For how long">
        {(id) => (
          <Select id={id} value={minutes} onChange={(e) => setMinutes(Number(e.target.value))}>
            {DURATIONS.map(([m, label]) => (
              <option key={m} value={m}>
                {label}
              </option>
            ))}
          </Select>
        )}
      </Field>
    </FormDialog>
  );
}

/** Asked for by the id at once; shown once the record says which organisation it is. */
export function TenantSupport({ tid, tenant }: { tid: string; tenant: Tenant | undefined }) {
  const mine = useTenants().data?.find((t) => t.id === tid);
  const support = useOperatorSupport(tid);
  const end = useEndSupport(tid);
  const [asking, setAsking] = useState(false);
  const { active, pending } = support;
  const current = active ?? pending;
  const open = (
    <Link to="/t/$tid" params={{ tid }} className="text-body font-medium text-accent-text hover:underline">
      Open organisation
    </Link>
  );
  if (tenant?.status === "deleting" || tenant?.status === "deleted") return null;
  return (
    <Section title="Support access" label="Support access">
      {!tenant ? (
        <LoadingRows rows={1} />
      ) : mine ? (
        <Card className="flex flex-wrap items-center justify-between gap-3 p-4">
          <p className="text-fg-muted">
            You belong to this organisation (role: {mine.tenant_role}) and act there with that role. Support access is for organisations you do not
            belong to.
          </p>
          {open}
        </Card>
      ) : (
        <QueryView query={support.query} rows={1}>
          {() => {
            const s = describe(tenant, active, pending, support.mine[0]);
            const shown = current ?? support.mine[0];
            return (
              <Card className="flex flex-wrap items-center justify-between gap-3 p-4">
                <div className="min-w-0">
                  <p className="flex flex-wrap items-center gap-2">
                    <StatusBadge kind="support" status={s.status} label={s.label} />
                    <span className="text-fg-muted">{s.text}</span>
                  </p>
                  {shown ? (
                    <p className="mt-1 text-small break-words text-fg-muted">
                      Last request, {formatDate(shown.requested_at)}: {shown.reason}
                    </p>
                  ) : null}
                </div>
                <div className="flex flex-wrap items-center gap-3">
                  {active ? open : null}
                  {current ? (
                    <Button loading={end.isPending} onClick={() => end.mutate(current.id)}>
                      {active ? "End now" : "Withdraw request"}
                    </Button>
                  ) : tenant.support_access !== "off" ? (
                    <Button variant="primary" onClick={() => setAsking(true)}>
                      Request support access
                    </Button>
                  ) : null}
                </div>
              </Card>
            );
          }}
        </QueryView>
      )}
      {tenant ? <RequestDialog tenant={tenant} open={asking} onClose={() => setAsking(false)} /> : null}
    </Section>
  );
}
