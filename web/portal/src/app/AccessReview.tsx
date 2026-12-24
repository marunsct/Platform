// SPDX-License-Identifier: Apache-2.0
// The review after the change to access only through roles, /t/<id>/apps?review=defaults
// (docs/review/2026-11-30-portals-roles-linking.md §2.5 and §2.6, screen R4): the grants the earlier rules probably
// made, and the admins who were given their role explicitly, either of which may be revoked.
import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleCheck } from "lucide-react";
import { accessNoticeDue } from "./accessNotice";
import { accessChanged } from "./collections";
import { useApp } from "./context";
import { grantPages, idGroups, memberName, useMembersById } from "./people";
import { keys, queries, useCurrentTenant } from "./queries";
import { ErrorState, Forbidden, LoadingRows, PageHeader, QueryView, errorText, formatDate } from "./states";
import { ApiError } from "../lib/api";
import type { App, Grant, Member, Tenant } from "../lib/types";
import { Button, ConfirmDialog, DataTable, EmptyState, InlineAlert, Section, useToast } from "../ui";

export interface ReviewRow {
  grant: Grant;
  member: Member;
  app: string;
}

/**
 * The grants to look at: those the server marks as probably made by the earlier rules, in two lists (an app's default
 * role given to someone who joined, and an admin's owner role the change made explicit).
 */
export function reviewRows(grants: Grant[], members: Member[], apps: App[]): { automatic: ReviewRow[]; admins: ReviewRow[] } {
  const automatic: ReviewRow[] = [];
  const admins: ReviewRow[] = [];
  const person = new Map(members.map((m) => [m.user_id, m]));
  const appName = new Map(apps.map((a) => [a.slug, a.name]));
  for (const grant of grants) {
    const member = person.get(grant.subject_id);
    // what a collection or a directory group gives is changed there
    if (!member || !grant.earlier_rule || grant.status !== "active" || grant.sources?.some((s) => s.kind !== "direct")) continue;
    (grant.earlier_rule === "admin" ? admins : automatic).push({ grant, member, app: appName.get(grant.app) ?? grant.app });
  }
  return { automatic, admins };
}

const BATCH = 500;

function ReviewTable({ tid, label, rows, empty, more }: { tid: string; label: string; rows: ReviewRow[]; empty: string; more?: { loading: boolean; load: () => void } }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [chosen, setChosen] = useState<Set<string>>(new Set());
  const [asking, setAsking] = useState(false);
  const selected = rows.filter((r) => chosen.has(r.grant.id));
  const revoke = useMutation({
    mutationFn: async (ids: string[]) => {
      let revoked = 0;
      const refused: string[] = [];
      for (let i = 0; i < ids.length; i += BATCH) {
        const out = await ep.revokeGrants(tid, ids.slice(i, i + BATCH));
        revoked += out.revoked.length;
        for (const r of out.refused) {
          refused.push(r.reason === "collection" ? `the collection ${r.collection ?? ""} gives it` : r.reason === "directory" ? "a directory group gives it" : "it was already gone");
        }
      }
      return { revoked, refused };
    },
    onSuccess: ({ revoked, refused }) => {
      setChosen(new Set());
      toast.success(revoked === 1 ? "1 role revoked" : `${revoked} roles revoked`);
      if (refused.length) toast.error(`${refused.length} not revoked`, [...new Set(refused)].join("; "));
    },
    onError: (e) => toast.error("Couldn't revoke", errorText(e)),
    onSettled: () => {
      setAsking(false);
      accessChanged(qc, tid);
    },
  });
  const toggle = (id: string, on: boolean) => {
    const next = new Set(chosen);
    if (on) next.add(id);
    else next.delete(id);
    setChosen(next);
  };
  const all = rows.length > 0 && selected.length === rows.length;
  return (
    <Section
      title={label}
      action={
        rows.length ? (
          <div className="flex flex-wrap items-center gap-3">
            <label className="flex items-center gap-2 text-small text-fg">
              <input type="checkbox" className="size-4 accent-accent" aria-label={`Select all: ${label}`} checked={all} onChange={(e) => setChosen(new Set(e.target.checked ? rows.map((r) => r.grant.id) : []))} />
              {more ? `Select the ${rows.length} shown` : "Select all"}
            </label>
            <Button size="sm" variant="danger" disabled={!selected.length} onClick={() => setAsking(true)}>
              Revoke selected
            </Button>
          </div>
        ) : null
      }
    >
      <DataTable
        label={label}
        rows={rows}
        rowKey={(r) => r.grant.id}
        rowName={(r) => `${memberName(r.member)}, ${r.grant.role} in ${r.app}`}
        empty={<EmptyState icon={<CircleCheck />} title="Nothing to review">{empty}</EmptyState>}
        columns={[
          {
            id: "person",
            header: "Person",
            priority: 1,
            cell: (r) => (
              <label className="flex items-center gap-2.5 py-1 font-medium break-words text-fg">
                <input
                  type="checkbox"
                  className="size-4 shrink-0 accent-accent"
                  aria-label={`Select ${memberName(r.member)}, ${r.grant.role} in ${r.app}`}
                  checked={chosen.has(r.grant.id)}
                  onChange={(e) => toggle(r.grant.id, e.target.checked)}
                />
                {memberName(r.member)}
              </label>
            ),
          },
          { id: "app", header: "App", cell: (r) => r.app },
          { id: "role", header: "Role", cell: (r) => r.grant.role },
          { id: "joined", header: "Joined", className: "text-fg-muted sm:whitespace-nowrap", cell: (r) => formatDate(r.member.joined_at) },
        ]}
      />
      {more ? (
        <div className="mt-3 flex justify-center">
          <Button loading={more.loading} onClick={more.load}>
            Load more
          </Button>
        </div>
      ) : null}
      <ConfirmDialog
        open={asking}
        onClose={() => setAsking(false)}
        onConfirm={() => revoke.mutate(selected.map((r) => r.grant.id))}
        loading={revoke.isPending}
        danger
        title={selected.length === 1 ? "Revoke 1 role?" : `Revoke ${selected.length} roles?`}
        description="The people lose these roles at their next token refresh. You can give a role again under App access."
        confirmLabel="Revoke"
      />
    </Section>
  );
}

/** The grants of one kind, read a page at a time with the people they name. */
function ReviewList({ tid, rule, label, empty, apps }: { tid: string; rule: "default" | "admin"; label: string; empty: string; apps: App[] }) {
  const { ep } = useApp();
  const grants = useInfiniteQuery(grantPages(ep, tid, { earlier_rule: rule }));
  const pages = grants.data?.pages ?? [];
  const members = useMembersById(tid, pages.flatMap((p) => idGroups(p.items.map((g) => g.subject_id))));
  const error = grants.data ? members.error : grants.error;
  if (error) return error instanceof ApiError && error.forbidden ? <Forbidden error={error} what="review access" /> : <ErrorState error={error} onRetry={() => void grants.refetch()} />;
  const rows = reviewRows(pages.flatMap((p) => p.items), [...members.byId.values()], apps);
  const list = rule === "admin" ? rows.admins : rows.automatic;
  if (grants.isPending || (members.pending && !list.length)) return <LoadingRows />;
  return <ReviewTable tid={tid} label={label} rows={list} empty={empty} more={grants.hasNextPage ? { loading: grants.isFetchingNextPage || members.pending, load: () => void grants.fetchNextPage() } : undefined} />;
}

function Review({ tid, tenant }: { tid: string; tenant: Tenant }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const { canManage } = useCurrentTenant();
  const apps = useQuery(queries.apps(ep));
  const access = tenant.access;
  const keep = useMutation({
    mutationFn: () => ep.keepAccess(tid),
    onSuccess: (now) => {
      qc.setQueryData<Tenant>(keys.tenant(tid), (t) => t && { ...t, access: now });
      toast.success("Kept: nothing was revoked");
    },
    onError: (e) => toast.error("Couldn't keep the roles", errorText(e)),
    onSettled: () => accessChanged(qc, tid),
  });
  return (
    <>
      <PageHeader
        title="Review access"
        description={
          <Link to="/t/$tid/apps" params={{ tid }} className="rounded-sm text-accent-text hover:underline">
            Back to App access
          </Link>
        }
        actions={
          canManage && accessNoticeDue(access) ? (
            <Button loading={keep.isPending} onClick={() => keep.mutate()}>
              Keep all
            </Button>
          ) : undefined
        }
      />
      <div className="flex flex-col gap-8">
        <InlineAlert title="How access to apps works has changed">
          <ul className="list-disc pl-5">
            <li>Only owners hold an app's owner role without being given it.</li>
            <li>Nothing is given by default: a person gets what their invitation, sign-up link, role collections or directory groups name.</li>
            <li>Everything else is a role given by hand or by a collection. Admins manage access, and a role they give themselves is recorded in the audit log.</li>
          </ul>
        </InlineAlert>
        {access && !access.changed_at ? <InlineAlert tone="warning">This organisation has not moved to these rules yet.</InlineAlert> : null}
        {access?.reviewed_at ? <InlineAlert>These roles were kept on {formatDate(access.reviewed_at)}. Any of them can still be revoked.</InlineAlert> : null}
        <QueryView query={apps}>
          {(a) => (
            <>
              <div className="flex flex-col gap-2">
                <p className="text-body text-fg-muted">
                  A guess: each of these is an app's default role, for the whole organisation, given as the person joined, before the change, and not by a collection or a directory group. Some may have been given by hand.
                </p>
                <ReviewList tid={tid} apps={a} rule="default" label="Probably given automatically" empty="No role looks as if it was given automatically." />
              </div>
              <ReviewList tid={tid} apps={a} rule="admin" label="Admins who were given their role explicitly" empty="No admin holds an app's owner role as a grant." />
            </>
          )}
        </QueryView>
      </div>
    </>
  );
}

export function AccessReview() {
  const { ep } = useApp();
  const { tid } = useCurrentTenant();
  const tenant = useQuery(queries.tenant(ep, tid));
  return (
    <QueryView query={tenant} forbidden="review access">
      {(t) => <Review tid={tid} tenant={t} />}
    </QueryView>
  );
}
