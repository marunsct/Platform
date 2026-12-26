// SPDX-License-Identifier: Apache-2.0
import { lazy, Suspense, useState, type MouseEvent, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { LifeBuoy } from "lucide-react";
import { AdminPage } from "../app/AdminPage";
import { useApp } from "../app/context";
import { idGroups, useMembersById } from "../app/people";
import { keys, queries, useCurrentTenant } from "../app/queries";
import { Card, LoadingRows, PageHeader, QueryView, errorText } from "../app/states";
import { spoken, until, useSupportDecision } from "../app/support";
import { UsageTable, usageMeters } from "../app/UsageTable";
import { SecuritySettings } from "./Security";
import { AssistantSettings, useAssistantSettings } from "./settings/Assistant";
import { PortalSettings, usePortalSettings } from "./settings/Portal";
import type { SupportAccess, SupportDecision, SupportPolicy, Tenant } from "../lib/types";
import { Button, DataTable, EmptyState, Field, FormDialog, Input, Meter, RadioCards, Section, StatusBadge, useToast } from "../ui";
import { locale } from "../i18n";

const UsageHistory = lazy(() => import("./settings/UsageHistory").then((m) => ({ default: m.UsageHistory })));

const POLICIES: Record<SupportPolicy, { label: string; text: string }> = {
  approval: { label: "With an owner's approval", text: "An operator's request waits until an owner approves it, and lapses after 24 hours. Choosing this ends access that started without approval." },
  allowed: { label: "Without approval", text: "An operator's access starts as soon as they ask. Owners are told by email and can revoke it." },
  off: { label: "Off", text: "Operators cannot ask for access. Choosing this ends access that is running and requests that are waiting." },
};

const when = (iso: string) => new Date(iso).toLocaleString(locale, { dateStyle: "medium", timeStyle: "short" });

function Policy({ tenant, owner }: { tenant: Tenant; owner: boolean }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  // what is chosen and not saved yet
  const [picked, setPicked] = useState<SupportPolicy | null>(null);
  const change = useMutation({
    mutationFn: (to: SupportPolicy) => ep.setSupportPolicy(tenant.id, to, tenant.version),
    onSuccess: (t) => {
      setPicked(null);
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
  const value = picked ?? current;
  if (!owner) {
    return (
      <Card className="p-4">
        <p className="text-fg">
          {POLICIES[current].label} <span className="text-small text-fg-muted">(only owners change this)</span>
        </p>
        <p className="mt-2 text-body text-fg-muted">{POLICIES[current].text}</p>
      </Card>
    );
  }
  return (
    <Card className="p-4">
      <form
        aria-label="Support access"
        className="flex flex-col items-start gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (value !== current) change.mutate(value);
        }}
      >
        <RadioCards
          label="Who may open this organisation"
          options={Object.entries(POLICIES).map(([v, p]) => ({ value: v as SupportPolicy, label: p.label, description: p.text }))}
          value={value}
          onChange={setPicked}
          disabled={change.isPending}
        />
        <Button type="submit" variant="primary" loading={change.isPending} disabled={value === current}>
          Save support access
        </Button>
      </form>
    </Card>
  );
}

function Requests({ tid, owner }: { tid: string; owner: boolean }) {
  const { ep } = useApp();
  const requests = useQuery(queries.supportAccess(ep, tid));
  // who answered is an id; members have names
  const members = useMembersById(tid, idGroups((requests.data ?? []).flatMap((a) => [a.auto_approved ? null : a.decided_by, a.state === "revoked" ? a.ended_by : null])));
  const decide = useSupportDecision(tid);
  const who = (id: string) => {
    const m = members.byId.get(id);
    return m?.email ?? m?.display_name ?? (members.pending ? "…" : "a former member");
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
          <DataTable
            label="Support access requests"
            rows={list}
            rowKey={(a) => a.id}
            columns={[
              {
                id: "request",
                header: "Request",
                priority: 1,
                cell: (a) => (
                  <div className="min-w-0 py-2">
                    <div className="font-medium break-all text-fg">{a.operator_email ?? "an operator"}</div>
                    <div className="max-w-xs text-small break-words text-fg-muted">{a.reason}</div>
                    <div className="text-small text-fg-muted">
                      {spoken(a.duration_minutes)}, asked {when(a.requested_at)}
                    </div>
                  </div>
                ),
              },
              {
                id: "state",
                header: "State",
                cell: (a) => (
                  <div className="min-w-0 py-2">
                    <StatusBadge kind="support" status={a.state} />
                    <div className="text-small text-fg-muted">
                      {a.state === "active" && a.expires_at ? <div>until {until(a.expires_at)}</div> : null}
                      {answer(a) ? <div className="break-words">{answer(a)}</div> : null}
                      {a.state === "revoked" && a.ended_by ? <div className="break-words">revoked by {who(a.ended_by)}</div> : null}
                    </div>
                  </div>
                ),
              },
              {
                id: "use",
                header: "Use",
                cell: (a) => <span className="text-small text-fg-muted">{a.uses ? `${a.uses} request${a.uses === 1 ? "" : "s"}, last ${when(a.last_used_at!)}` : "not used"}</span>,
              },
            ]}
            inlineActions={2}
            actions={
              owner
                ? (a) => {
                    const act = (label: string, action: SupportDecision, danger = false) => ({ label, danger, disabled: decide.isPending, onSelect: () => decide.mutate({ id: a.id, action }) });
                    if (a.state === "pending") return [act("Deny", "deny"), act("Approve", "approve")];
                    return a.state === "active" ? [act("Revoke", "revoke", true)] : [];
                  }
                : undefined
            }
          />
        )
      }
    </QueryView>
  );
}

function PlanAndUsage({ tid }: { tid: string }) {
  const { ep } = useApp();
  const entitlements = useQuery(queries.entitlements(ep, tid));
  const [earlier, setEarlier] = useState(false);
  return (
    <Section title="Plan and usage" label="Plan and usage">
      <QueryView query={entitlements} forbidden="see the plan" rows={3}>
        {(e) => (
          <div className="flex flex-col gap-3">
            <p className="text-body text-fg-muted">
              Plan: {e.plan ? e.plan.name || e.plan.id : "none"}. The installation's operators set it.
            </p>
            <Card className="grid gap-4 p-4 sm:grid-cols-2">
              {usageMeters(e).map((m) => (
                <Meter key={m.label} {...m} />
              ))}
            </Card>
            <UsageTable entitlements={e} />
            <div>
              <Button aria-expanded={earlier} onClick={() => setEarlier(!earlier)}>
                Earlier months
              </Button>
            </div>
            {earlier ? (
              <Suspense fallback={<LoadingRows rows={3} />}>
                <UsageHistory tid={tid} />
              </Suspense>
            ) : null}
          </div>
        )}
      </QueryView>
    </Section>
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
    <Section
      title="Delete organisation"
      label="Delete organisation"
      description="Everyone loses access at once. An owner can restore it during the grace period; after that its data is deleted in every app for good."
      className="rounded-md border border-danger p-4"
    >
      <div>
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
      </div>
      <FormDialog
        open={open}
        onClose={() => setOpen(false)}
        title={`Delete ${t.name}?`}
        description="Its members, apps and data go with it once the grace period ends."
        onSubmit={() => del.mutate()}
        submitLabel={`Delete ${t.name}`}
        danger
        loading={del.isPending}
        disabled={!ready}
        error={del.error ? errorText(del.error) : null}
        fields={{ name: /./ }}
      >
        {(errors) => (
          <Field label="Type the organisation's name to confirm" error={errors.name}>
            {(id) => <Input id={id} value={typed} onChange={(e) => setTyped(e.target.value)} autoFocus autoComplete="off" placeholder={t.name} />}
          </Field>
        )}
      </FormDialog>
    </Section>
  );
}

/** A section "On this page" can lead to. */
function Anchor({ id, children }: { id: string; children: ReactNode }) {
  return (
    <div id={id} tabIndex={-1} className="scroll-mt-20 outline-none">
      {children}
    </div>
  );
}

function OnThisPage({ sections }: { sections: [id: string, name: string][] }) {
  const go = (id: string) => (e: MouseEvent) => {
    // the address stays as it is: the router owns it
    e.preventDefault();
    const target = document.getElementById(id);
    target?.scrollIntoView?.({ block: "start" });
    target?.focus({ preventScroll: true });
  };
  return (
    <nav aria-label="On this page" className="sticky top-20 hidden self-start lg:block">
      <p className="mb-1 px-2 text-caption text-fg-muted">On this page</p>
      <ul className="flex flex-col">
        {sections.map(([id, name]) => (
          <li key={id}>
            <a href={`#${id}`} onClick={go(id)} className="block rounded-sm px-2 py-1.5 text-small text-fg-muted hover:bg-bg-muted hover:text-fg">
              {name}
            </a>
          </li>
        ))}
      </ul>
    </nav>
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
  const tenant = useQuery(queries.tenant(ep, tid));
  const assistant = useAssistantSettings(tid);
  const portal = usePortalSettings(tid);
  const sections: [string, string][] = [
    ...(portal ? [["settings-portal", "Portal"] as [string, string]] : []),
    ["settings-support", "Support access"],
    ["settings-security", "Security policy"],
    ["settings-sso", "Single sign-on only"],
    ...(assistant ? [["settings-assistant", "Assistant"] as [string, string]] : []),
    ["settings-plan", "Plan and usage"],
    ...(isOwner && tenant.data ? [["settings-delete", "Delete organisation"] as [string, string]] : []),
  ];
  return (
    <>
      <PageHeader title="Settings" />
      <div className="lg:grid lg:grid-cols-[12rem_minmax(0,var(--container-form))] lg:gap-8">
        <OnThisPage sections={sections} />
        <div className="flex max-w-form min-w-0 flex-col gap-8">
          {portal ? (
            <Anchor id="settings-portal">
              <PortalSettings tid={tid} />
            </Anchor>
          ) : null}
          <Anchor id="settings-support">
            <Section
              title="Support access"
              label="Support access"
              description="Whether the installation's operators may look at this organisation's admin pages to help you: read-only, for at most 8 hours at a time, under their own name. Every request, answer and use is listed here and in the audit log."
            >
              <div className="flex flex-col gap-4">
                <QueryView query={tenant} forbidden="see this organisation" rows={1}>
                  {(t) => <Policy tenant={t} owner={isOwner} />}
                </QueryView>
                <Requests tid={tid} owner={isOwner} />
              </div>
            </Section>
          </Anchor>
          <SecuritySettings tid={tid} />
          {assistant ? (
            <Anchor id="settings-assistant">
              <AssistantSettings tid={tid} status={assistant} />
            </Anchor>
          ) : null}
          <Anchor id="settings-plan">
            <PlanAndUsage tid={tid} />
          </Anchor>
          {isOwner && tenant.data ? (
            <Anchor id="settings-delete">
              <DeleteOrganisation tenant={tenant.data} />
            </Anchor>
          ) : null}
        </div>
      </div>
    </>
  );
}
