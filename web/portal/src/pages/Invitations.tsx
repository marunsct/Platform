// SPDX-License-Identifier: Apache-2.0
import { lazy, Suspense, useState } from "react";
import { keepPreviousData, useInfiniteQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { Search, UserPlus } from "lucide-react";
import { AdminPage } from "../app/AdminPage";
import { useAppName } from "../app/appName";
import { useCollections } from "../app/collections";
import { useCommand } from "../app/commands";
import { useApp } from "../app/context";
import { JoinPolicy } from "../app/JoinPolicy";
import { optimisticPages } from "../app/optimistic";
import { keys, queries, searchText, useCurrentTenant } from "../app/queries";
import { ErrorState, Forbidden, LoadingRows, PageHeader, errorText, formatDate, formatDateTime, relative } from "../app/states";
import { ApiError } from "../lib/api";
import { needsInvitation } from "../lib/errors";
import { cleared, prefill } from "../lib/prefill";
import type { Invitation, InvitationState } from "../lib/types";
import { Badge, Button, ConfirmDialog, cx, DataTable, EmptyState, FilterBar, InfiniteList, StatusBadge, Tooltip, useToast, type Column, type RowAction } from "../ui";
import { InviteDialog, LinkDialog } from "./InviteDialog";
import { usePageSearch } from "./usePageSearch";
import { VIRTUAL_ABOVE, VirtualTable } from "./VirtualTable";

export { LinkDialog };

// self sign-up loads with the section, apart from the entry bundle
const SignupLinks = lazy(() => import("../app/SignupLinks").then((m) => ({ default: m.SignupLinks })));

export function StateBadge({ state }: { state: InvitationState }) {
  return <StatusBadge kind="invitation" status={state} />;
}

const STATES: InvitationState[] = ["pending", "accepted", "expired", "revoked"];
const capital = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

/** One button per state, each with how many invitations are in it; the pressed one is shown. */
function StateChips({ counts, value, onChange }: { counts: Record<InvitationState, number>; value: string; onChange: (state: string) => void }) {
  return (
    <div role="group" aria-label="State" className="mb-3 flex flex-wrap gap-2">
      {["", ...STATES].map((s) => (
        <button
          key={s}
          type="button"
          aria-pressed={value === s}
          onClick={() => onChange(s)}
          className={cx(
            "press inline-flex h-(--control-h-sm) items-center gap-1.5 rounded-full border px-3 text-small font-medium",
            value === s ? "border-accent bg-accent-subtle text-accent-text" : "border-border-strong bg-bg-elevated text-fg-muted hover:text-fg",
          )}
        >
          {s ? capital(s) : "All"}
          <span className="tabular">({s ? counts[s as InvitationState] : STATES.reduce((n, x) => n + counts[x], 0)})</span>
        </button>
      ))}
    </div>
  );
}

export function InvitationsPage() {
  return (
    <AdminPage title="Invitations" what="see and send invitations">
      <InvitationsContent />
    </AdminPage>
  );
}

function InvitationsContent() {
  const appName = useAppName();
  const { ep } = useApp();
  const { tid, canManage, isOwner } = useCurrentTenant();
  const qc = useQueryClient();
  const toast = useToast();
  const [search, setSearch] = usePageSearch<{ invite?: boolean; signup?: boolean; q?: string; state?: string }>();
  const [sent, setSent] = useState<Invitation | null>(null);
  const [revoking, setRevoking] = useState<Invitation | null>(null);
  // closing the dialog takes what its link carried out of the address
  const setInviting = (invite: boolean) => setSearch({ invite, ...(invite ? {} : cleared("invite")) });
  const q = searchText(search, "q").trim();
  const state = searchText(search, "state");
  const invitations = useInfiniteQuery({ ...queries.invitations(ep, tid, { q, state }), placeholderData: keepPreviousData });
  // how many of each state the search finds; none at all: nobody was ever invited
  const counts = invitations.data?.pages[0]?.states;
  const none = !q && !!counts && STATES.every((s) => !counts[s]);
  useCommand({ id: "invitation.invite", label: "Invite people", run: () => setInviting(true), when: canManage });
  // the names of the collections invitations give, asked for only when one names any
  const collections = useCollections(tid, !!invitations.data?.pages.some((p) => p.items.some((i) => i.collections?.length)));

  const change = (id: string, to: (x: Invitation) => Invitation) =>
    optimisticPages<Invitation>(qc, keys.invitations(tid), { update: (x) => (x.id === id ? to(x) : x) });
  const settled = () => void qc.invalidateQueries({ queryKey: keys.invitations(tid) });

  const resend = useMutation({
    mutationFn: (inv: Invitation) => ep.resendInvitation(tid, inv.id),
    // the count and the state show at once; the new link comes with the reply
    onMutate: (inv) => change(inv.id, (x) => ({ ...x, sent_count: x.sent_count + 1, state: "pending" })),
    onSuccess: setSent,
    onError: (e, _inv, rollback) => {
      rollback?.();
      toast.error("Couldn't resend", errorText(e) + (needsInvitation(e) ? " Use Invite people to send them a normal invitation instead." : ""));
    },
    onSettled: settled,
  });
  const revoke = useMutation({
    mutationFn: (inv: Invitation) => ep.revokeInvitation(tid, inv.id),
    onMutate: (inv) => {
      setRevoking(null);
      return change(inv.id, (x) => ({ ...x, state: "revoked" }));
    },
    onSuccess: (_r, inv) => toast.success(`Invitation for ${inv.email} revoked`),
    onError: (e, _inv, rollback) => {
      rollback?.();
      toast.error("Couldn't revoke", errorText(e));
    },
    onSettled: settled,
  });

  const columns: Column<Invitation>[] = [
    {
      id: "email",
      header: "Email",
      priority: 1,
      cell: (inv) => (
        <div className="min-w-0 py-1">
          <div className="font-medium break-all text-fg">{inv.email}</div>
          <div className="text-small text-fg-muted">
            sent {inv.sent_count}× · {formatDate(inv.created_at)}
            {inv.deliver_to ? ` · to ${inv.deliver_to}` : ""}
          </div>
        </div>
      ),
    },
    {
      id: "roles",
      header: "Roles",
      cell: (inv) => (
        <div className="flex flex-wrap gap-1 max-sm:justify-end">
          <Badge tone={inv.tenant_role === "member" ? "neutral" : "accent"}>{inv.tenant_role}</Badge>
          {inv.collections?.map((id) => (
            <Badge key={id}>collection: {collections.data?.find((c) => c.id === id)?.name ?? "…"}</Badge>
          ))}
          {inv.app_roles?.map((r) => (
            <Badge key={r.app + r.role}>
              {appName(r.app)}: {r.role}
            </Badge>
          ))}
        </div>
      ),
    },
    { id: "state", header: "State", cell: (inv) => <StateBadge state={inv.state} /> },
    {
      id: "expires",
      header: "Expires",
      className: "text-fg-muted sm:whitespace-nowrap",
      cell: (inv) =>
        inv.state === "pending" ? (
          <Tooltip label={formatDateTime(inv.expires_at)}>
            <span tabIndex={0} className="rounded-sm">
              {relative(inv.expires_at)}
            </span>
          </Tooltip>
        ) : (
          "—"
        ),
    },
  ];

  const actions = (inv: Invitation): RowAction[] => {
    if (!canManage || (!isOwner && inv.tenant_role === "owner")) return [];
    const busy = resend.isPending && resend.variables?.id === inv.id;
    return [
      // a row being sent keeps its button, whatever state it shows meanwhile
      ...(inv.state === "pending" || inv.state === "expired" ? [{ label: "Resend", loading: busy, onSelect: () => resend.mutate(inv) }] : []),
      ...(inv.state === "pending" ? [{ label: "Revoke", danger: true, disabled: busy, onSelect: () => setRevoking(inv) }] : []),
    ];
  };

  return (
    <>
      <PageHeader
        title="Invitations"
        description="Invite people by email with their organisation role and app roles. Links expire after 7 days."
        actions={
          canManage ? (
            <Button variant="primary" icon={<UserPlus aria-hidden className="size-4" />} onClick={() => setInviting(true)}>
              Invite people
            </Button>
          ) : undefined
        }
      />
      {canManage ? <JoinPolicy /> : null}
      {canManage ? (
        <Suspense fallback={null}>
          <SignupLinks tid={tid} prefill={search.signup ? prefill("signup", search).values : undefined} onClosed={() => setSearch({ signup: false, ...cleared("signup") })} />
        </Suspense>
      ) : null}
      {counts && !none ? (
        <>
          <FilterBar fields={[{ type: "search", name: "q", label: "Search invitations", placeholder: "Search by email" }]} values={{ q: search.q }} onChange={(v) => setSearch({ q: v.q })} />
          <StateChips counts={counts} value={state} onChange={(s) => setSearch({ state: s })} />
        </>
      ) : null}
      <InfiniteList
        query={invitations}
        items={(d) => d.pages.flatMap((p) => p.items)}
        skeleton={<LoadingRows />}
        renderError={(e, retry) => (e instanceof ApiError && e.forbidden ? <Forbidden error={e} what="see and send invitations" /> : <ErrorState error={e} onRetry={retry} />)}
        empty={
          none ? (
            <EmptyState
              illustration="people"
              title="No invitations yet"
              ask="empty"
              action={
                canManage ? (
                  <Button variant="primary" onClick={() => setInviting(true)}>
                    Invite people
                  </Button>
                ) : undefined
              }
            >
              Invited people show here until they join, and afterwards as accepted.
            </EmptyState>
          ) : (
            <EmptyState icon={<Search />} title="No invitations match">
              Try another address or state.
            </EmptyState>
          )
        }
      >
        {(rows) =>
          rows.length > VIRTUAL_ABOVE ? (
            <VirtualTable label="Invitations" columns={columns} rows={rows} rowKey={(i) => i.id} actions={actions} />
          ) : (
            <DataTable label="Invitations" columns={columns} rows={rows} rowKey={(i) => i.id} rowName={(i) => i.email} actions={actions} inlineActions={2} />
          )
        }
      </InfiniteList>
      {canManage ? (
        <InviteDialog
          open={!!search.invite}
          initial={prefill("invite", search).values}
          onClose={() => setInviting(false)}
          onSent={(inv) => {
            setInviting(false);
            setSent(inv);
          }}
        />
      ) : null}
      <LinkDialog inv={sent} onClose={() => setSent(null)} />
      <ConfirmDialog
        open={revoking !== null}
        onClose={() => setRevoking(null)}
        onConfirm={() => revoking && revoke.mutate(revoking)}
        danger
        title="Revoke this invitation?"
        description={`The link sent to ${revoking?.email ?? ""} stops working. You can invite them again later.`}
        confirmLabel="Revoke"
      />
    </>
  );
}
