// SPDX-License-Identifier: Apache-2.0
// The parts of an organisation's home that may come a moment after the page, in a chunk of their own: the button
// that copies its address name, the dialog that renames it and, for those who administer it, what needs attention, the plan's usage, the latest
// events and the record itself. A read that fails leaves its part out: the page it links to says why.
import { useState, type ReactNode } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ChevronRight, Copy, TriangleAlert } from "lucide-react";
import { accessNoticeDue } from "../app/accessNotice";
import { useApp } from "../app/context";
import { keys, queries } from "../app/queries";
import { errorText, formatDate, formatDateTime } from "../app/states";
import { usageMeters } from "../app/UsageTable";
import type { Tenant } from "../lib/types";
import { Card, CardSkeleton, DescriptionList, Field, FormDialog, IconButton, Input, Meter, Section, useCopy, useToast } from "../ui";

export function CopySlug({ slug }: { slug: string }) {
  const { state, copy } = useCopy();
  return (
    <span className="inline-flex flex-wrap items-center gap-1">
      <span className="font-mono text-small select-all">{slug}</span>
      <IconButton label="Copy address name" size="sm" onClick={() => void copy(slug)}>
        <Copy aria-hidden className="size-3.5" />
      </IconButton>
      {state === "failed" ? <span className="text-small text-warning">Couldn't copy: select the address name and copy it.</span> : null}
    </span>
  );
}

/** Renames the organisation; a refusal is said in the dialog, which keeps what was typed. */
export function RenameDialog({ tenant, onClose }: { tenant: Tenant; onClose: () => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState(tenant.name);
  const rename = useMutation({
    mutationFn: () => ep.renameTenant(tenant.id, name.trim(), tenant.version),
    onSuccess: (t) => {
      qc.setQueryData(keys.tenant(tenant.id), t);
      void qc.invalidateQueries({ queryKey: keys.tenants });
      onClose();
      toast.success("Organisation renamed");
    },
    // it may have been changed meanwhile: the next try goes with the record's version of now
    onError: () => void qc.invalidateQueries({ queryKey: keys.tenant(tenant.id), exact: true }),
  });
  return (
    <FormDialog
      open
      onClose={onClose}
      title="Rename organisation"
      submitLabel="Save"
      loading={rename.isPending}
      disabled={!name.trim()}
      error={rename.error ? errorText(rename.error) : null}
      onSubmit={() => rename.mutate()}
    >
      <Field label="Name">{(id) => <Input id={id} value={name} onChange={(e) => setName(e.target.value)} autoFocus maxLength={200} />}</Field>
    </FormDialog>
  );
}

const textLink = "rounded-sm text-small text-accent-text hover:underline";

interface Notice {
  key: string;
  text: string;
  to: "/t/$tid/settings" | "/t/$tid/invitations" | "/t/$tid/audit" | "/t/$tid/sso" | "/t/$tid/apps";
  search?: { view: "destinations" } | { review: "defaults" };
}

/** Only what needs someone to act, each a link to where it is done; nothing at all when nothing does. */
export function NeedsAttention({ tid }: { tid: string }) {
  const { ep } = useApp();
  const support = useQuery(queries.supportAccess(ep, tid));
  const expiring = useQuery(queries.pendingInvitations(ep, tid, true)).data ?? 0;
  const entitlements = useQuery(queries.entitlements(ep, tid));
  const sinks = useQuery(queries.auditSinks(ep, tid));
  // the domains' answer says whether an identity provider is connected: …/sso itself answers 404 while none is
  const domains = useQuery(queries.domainsState(ep, tid));

  const tenant = useQuery(queries.tenant(ep, tid));

  const notices: Notice[] = [];
  if (accessNoticeDue(tenant.data?.access)) {
    notices.push({ key: "access", text: "How access to apps works has changed", to: "/t/$tid/apps", search: { review: "defaults" } });
  }
  if (support.data?.some((a) => a.state === "pending")) {
    notices.push({ key: "support", text: "A support access request is waiting for an answer", to: "/t/$tid/settings" });
  }
  if (expiring) {
    notices.push({ key: "invitations", text: expiring === 1 ? "1 invitation expires within two days" : `${expiring} invitations expire within two days`, to: "/t/$tid/invitations" });
  }
  for (const m of entitlements.data ? usageMeters(entitlements.data) : []) {
    // a limit of nothing is something the plan leaves out, not one that was reached
    if (m.limit !== null && m.limit > 0 && m.used >= m.limit) {
      notices.push({ key: `limit-${m.label}`, text: `${m.label}: at the limit (${m.used} of ${m.limit})`, to: "/t/$tid/settings" });
    }
  }
  const failing = sinks.data?.filter((s) => s.status === "failing").length ?? 0;
  if (failing) {
    const text = failing === 1 ? "An audit streaming destination is failing" : `${failing} audit streaming destinations are failing`;
    notices.push({ key: "sinks", text, to: "/t/$tid/audit", search: { view: "destinations" } });
  }
  for (const d of domains.data?.items.filter((d) => !d.verified) ?? []) {
    notices.push({ key: `domain-${d.domain}`, text: `Domain ${d.domain} is waiting for verification`, to: "/t/$tid/sso" });
  }
  // single sign-on applies to the verified domains' addresses, so it is worth requiring only once one is verified
  const sso = domains.data?.sso;
  if (sso?.connected && !sso.sso_only && domains.data?.items.some((d) => d.verified)) {
    notices.push({ key: "sso", text: "Single sign-on is connected but not required", to: "/t/$tid/sso" });
  }
  if (!notices.length) return null;
  return (
    <Section title="Needs attention" className="mb-8">
      <Card>
        <ul className="divide-y divide-border">
          {notices.map((n) => (
            <li key={n.key}>
              <Link to={n.to} params={{ tid }} search={n.search as never} className="flex min-h-11 items-center gap-3 px-4 py-2 text-body text-fg hover:bg-bg-muted">
                <TriangleAlert aria-hidden className="size-4 shrink-0 text-warning" />
                <span className="min-w-0 flex-1 break-words">{n.text}</span>
                <ChevronRight aria-hidden className="size-4 shrink-0 text-fg-subtle" />
              </Link>
            </li>
          ))}
        </ul>
      </Card>
    </Section>
  );
}

/** A part of the page that comes from one read: its skeleton while it loads, nothing if it cannot be read. */
function Part<T>({ title, action, query, children }: { title: string; action: ReactNode; query: { data: T | undefined; isError: boolean }; children: (data: T) => ReactNode }) {
  if (query.isError && query.data === undefined) return null;
  return (
    <Section title={title} action={action} className="min-w-0">
      {query.data === undefined ? <CardSkeleton /> : children(query.data)}
    </Section>
  );
}

/** Plan and usage, and the latest events. */
export function Activity({ tid }: { tid: string }) {
  const { ep } = useApp();
  const entitlements = useQuery(queries.entitlements(ep, tid));
  const recent = useQuery(queries.recentAudit(ep, tid));
  return (
    <div className="mt-8 grid items-start gap-6 lg:grid-cols-2">
      <Part
        title="Plan and usage"
        query={entitlements}
        action={
          <Link to="/t/$tid/settings" params={{ tid }} className={textLink}>
            See limits in Settings
          </Link>
        }
      >
        {(e) => (
          <Card className="flex flex-col gap-4 p-4">
            <p className="text-small text-fg-muted">{e.plan ? `Plan: ${e.plan.name}` : "No plan"}</p>
            {usageMeters(e).map((m) => (
              <Meter key={m.label} label={m.label} used={m.used} limit={m.limit} />
            ))}
          </Card>
        )}
      </Part>
      <Part
        title="Recent activity"
        query={recent}
        action={
          <Link to="/t/$tid/audit" params={{ tid }} className={textLink}>
            Open the audit log
          </Link>
        }
      >
        {(page) => (
          <Card>
            {page.items?.length ? (
              <ol className="divide-y divide-border">
                {page.items.slice(0, 5).map((e) => (
                  <li key={e.id} className="flex flex-col gap-0.5 px-4 py-2.5">
                    <code className="font-mono text-small break-all text-fg">{e.action}</code>
                    <span className="text-caption font-normal break-all text-fg-muted">
                      {e.actor.email || e.actor.id?.slice(0, 8) || e.actor.kind} · <time dateTime={e.time}>{formatDateTime(e.time)}</time>
                    </span>
                  </li>
                ))}
              </ol>
            ) : (
              <p className="p-4 text-body text-fg-muted">No events yet.</p>
            )}
          </Card>
        )}
      </Part>
    </div>
  );
}

export function Facts({ tenant: t }: { tenant: Tenant }) {
  return (
    <Card className="mt-6">
      <DescriptionList
        items={[
          { label: "Kind", value: t.kind },
          { label: "Default data placement", value: t.data_mode_default },
          { label: "Created", value: formatDate(t.created_at) },
          { label: "Organisation id", value: t.id, copy: t.id, mono: true },
        ]}
      />
    </Card>
  );
}
