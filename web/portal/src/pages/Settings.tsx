// SPDX-License-Identifier: Apache-2.0
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { LifeBuoy } from "lucide-react";
import { AdminPage } from "../app/AdminPage";
import { useApp } from "../app/context";
import { keys, useCurrentTenant } from "../app/queries";
import { Card, PageHeader, QueryView, errorText } from "../app/states";
import { spoken, until, useSupportDecision } from "../app/support";
import { UsageTable } from "../app/UsageTable";
import { SecuritySettings } from "./Security";
import type { SupportAccess, SupportPolicy, Tenant } from "../lib/types";
import { Badge, Button, Dialog, EmptyState, Field, Input, Select, Table, Td, Th, THead, Tr, useToast, type Tone } from "../ui";

const POLICIES: Record<SupportPolicy, { label: string; text: string }> = {
  approval: { label: "With an owner's approval", text: "An operator's request waits until an owner approves it, and lapses after 24 hours. Choosing this ends access that started without approval." },
  allowed: { label: "Without approval", text: "An operator's access starts as soon as they ask. Owners are told by email and can revoke it." },
  off: { label: "Off", text: "Operators cannot ask for access. Choosing this ends access that is running and requests that are waiting." },
};

const tones: Record<SupportAccess["state"], Tone> = { pending: "warning", active: "accent", denied: "neutral", expired: "neutral", revoked: "neutral", ended: "neutral" };

const when = (iso: string) => new Date(iso).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });

function Policy({ tenant, owner }: { tenant: Tenant; owner: boolean }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const change = useMutation({
    mutationFn: (to: SupportPolicy) => ep.setSupportPolicy(tenant.id, to, tenant.version),
    onSuccess: (t) => {
      qc.setQueryData(keys.tenant(tenant.id), t);
      void qc.invalidateQueries({ queryKey: keys.supportAccess(tenant.id) }); // some may have been revoked
      toast.success("Support access setting saved");
    },
    onError: (e) => {
      toast.error("Couldn't save the setting", errorText(e));
      void qc.invalidateQueries({ queryKey: keys.tenant(tenant.id) });
    },
  });
  const current = tenant.support_access ?? "approval";
  return (
    <Card className="p-4">
      {owner ? (
        <div className="max-w-xs">
          <Field label="Who may open this organisation">
            {(id) => (
              <Select id={id} value={change.isPending ? change.variables : current} disabled={change.isPending} onChange={(e) => change.mutate(e.target.value as SupportPolicy)}>
                {Object.entries(POLICIES).map(([value, p]) => (
                  <option key={value} value={value}>
                    {p.label}
                  </option>
                ))}
              </Select>
            )}
          </Field>
        </div>
      ) : (
        <p className="text-fg">
          {POLICIES[current].label} <span className="text-xs text-fg-muted">(only owners change this)</span>
        </p>
      )}
      <p className="mt-2 text-[13px] text-fg-muted">{POLICIES[current].text}</p>
    </Card>
  );
}

function Requests({ tid, owner }: { tid: string; owner: boolean }) {
  const { ep } = useApp();
  const requests = useQuery({ queryKey: keys.supportAccess(tid), queryFn: () => ep.supportAccess(tid) });
  // who answered is an id; members have names
  const members = useQuery({ queryKey: keys.members(tid), queryFn: () => ep.members(tid) });
  const decide = useSupportDecision(tid);
  const who = (id: string) => {
    const m = members.data?.find((x) => x.user_id === id);
    return m?.email ?? m?.display_name ?? "a former member";
  };
  const answer = (a: SupportAccess) => {
    if (a.auto_approved) return "approved without an owner";
    if (!a.decided_by) return null;
    return `${a.state === "denied" ? "denied" : "approved"} by ${who(a.decided_by)}`;
  };
  return (
    <QueryView query={requests} forbidden="see support access requests" rows={2}>
      {(list) =>
        list.length === 0 ? (
          <EmptyState icon={<LifeBuoy />} title="No operator has asked for access" />
        ) : (
          <Table>
            <THead>
              <tr>
                <Th>Request</Th>
                <Th>State</Th>
                <Th className="hidden md:table-cell">Use</Th>
                <Th className="w-40" aria-label="Actions" />
              </tr>
            </THead>
            <tbody>
              {list.map((a) => (
                <Tr key={a.id}>
                  <Td className="py-2">
                    <div className="font-medium text-fg">{a.operator_email ?? "an operator"}</div>
                    <div className="max-w-xs text-xs break-words text-fg-muted">{a.reason}</div>
                    <div className="text-xs text-fg-subtle">
                      {spoken(a.duration_minutes)}, asked {when(a.requested_at)}
                    </div>
                  </Td>
                  <Td className="py-2">
                    <Badge tone={tones[a.state]}>{a.state}</Badge>
                    <div className="text-xs text-fg-muted">
                      {a.state === "active" && a.expires_at ? <div>until {until(a.expires_at)}</div> : null}
                      {answer(a) ? <div className="break-words">{answer(a)}</div> : null}
                      {a.state === "revoked" && a.ended_by ? <div className="break-words">revoked by {who(a.ended_by)}</div> : null}
                    </div>
                  </Td>
                  <Td className="hidden py-2 text-xs text-fg-muted md:table-cell">
                    {a.uses ? `${a.uses} request${a.uses === 1 ? "" : "s"}, last ${when(a.last_used_at!)}` : "not used"}
                  </Td>
                  <Td className="py-2 text-right whitespace-nowrap">
                    {owner && a.state === "pending" ? (
                      <>
                        <Button size="sm" variant="ghost" disabled={decide.isPending} onClick={() => decide.mutate({ id: a.id, action: "deny" })}>
                          Deny
                        </Button>
                        <Button size="sm" disabled={decide.isPending} onClick={() => decide.mutate({ id: a.id, action: "approve" })}>
                          Approve
                        </Button>
                      </>
                    ) : null}
                    {owner && a.state === "active" ? (
                      <Button size="sm" disabled={decide.isPending} onClick={() => decide.mutate({ id: a.id, action: "revoke" })}>
                        Revoke
                      </Button>
                    ) : null}
                  </Td>
                </Tr>
              ))}
            </tbody>
          </Table>
        )
      }
    </QueryView>
  );
}

function PlanAndUsage({ tid }: { tid: string }) {
  const { ep } = useApp();
  const entitlements = useQuery({ queryKey: keys.entitlements(tid), queryFn: () => ep.entitlements(tid) });
  return (
    <section aria-label="Plan and usage" className="mt-8">
      <h2 className="mb-3 text-sm font-semibold text-fg">Plan and usage</h2>
      <QueryView query={entitlements} forbidden="see the plan" rows={3}>
        {(e) => (
          <>
            <p className="mb-2 text-[13px] text-fg-muted">
              Plan: {e.plan ? e.plan.name || e.plan.id : "none"}. The installation's operators set it.
            </p>
            <UsageTable entitlements={e} />
          </>
        )}
      </QueryView>
    </section>
  );
}

function DeleteOrganisation({ tenant: t }: { tenant: Tenant }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [typed, setTyped] = useState("");
  const del = useMutation({
    mutationFn: () => ep.deleteTenant(t.id, t.version),
    onSuccess: () => {
      setOpen(false);
      toast.success(`${t.name} is pending deletion`);
    },
    // the list says it is pending deletion, and the page changes; after a refusal the record is read again
    onSettled: () => Promise.all([qc.invalidateQueries({ queryKey: keys.tenant(t.id) }), qc.invalidateQueries({ queryKey: keys.tenants })]),
  });
  const ready = typed.trim() === t.name.trim();
  return (
    <section aria-label="Delete organisation" className="mt-8">
      <h2 className="text-sm font-semibold text-fg">Delete organisation</h2>
      <p className="mt-1 mb-3 text-[13px] text-fg-muted">
        Everyone loses access at once. An owner can restore it during the grace period; after that its data is deleted in every app for good.
      </p>
      <Button
        variant="danger"
        onClick={() => {
          setTyped("");
          del.reset();
          setOpen(true);
        }}
      >
        Delete organisation
      </Button>
      <Dialog
        open={open}
        onClose={() => setOpen(false)}
        title={`Delete ${t.name}?`}
        description="Its members, apps and data go with it once the grace period ends."
        onSubmit={() => ready && del.mutate()}
        footer={
          <>
            <Button onClick={() => setOpen(false)}>Cancel</Button>
            <Button type="submit" variant="danger" loading={del.isPending} disabled={!ready}>
              Delete {t.name}
            </Button>
          </>
        }
      >
        <Field label="Type the organisation's name to confirm" error={del.error ? errorText(del.error) : undefined}>
          {(id) => <Input id={id} value={typed} onChange={(e) => setTyped(e.target.value)} autoFocus autoComplete="off" placeholder={t.name} />}
        </Field>
      </Dialog>
    </section>
  );
}

export function SettingsPage() {
  return (
    <AdminPage title="Settings" what="see the organisation's settings">
      <SettingsContent />
    </AdminPage>
  );
}

function SettingsContent() {
  const { ep } = useApp();
  const { tid, isOwner } = useCurrentTenant();
  const tenant = useQuery({ queryKey: keys.tenant(tid), queryFn: () => ep.tenant(tid) });
  return (
    <>
      <PageHeader title="Settings" />
      <section aria-label="Support access">
        <h2 className="text-sm font-semibold text-fg">Support access</h2>
        <p className="mt-1 mb-3 text-[13px] text-fg-muted">
          Whether the installation's operators may look at this organisation's admin pages to help you: read-only, for at most 8 hours at a time,
          under their own name. Every request, answer and use is listed here and in the audit log.
        </p>
        <div className="flex flex-col gap-4">
          <QueryView query={tenant} forbidden="see this organisation" rows={1}>
            {(t) => <Policy tenant={t} owner={isOwner} />}
          </QueryView>
          <Requests tid={tid} owner={isOwner} />
        </div>
      </section>
      <SecuritySettings tid={tid} />
      <PlanAndUsage tid={tid} />
      {isOwner && tenant.data ? <DeleteOrganisation tenant={tenant.data} /> : null}
    </>
  );
}
