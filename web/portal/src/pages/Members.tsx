// SPDX-License-Identifier: Apache-2.0
import { useMemo, useState } from "react";
import { keepPreviousData, useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Search, UserPlus } from "lucide-react";
import { useAppName } from "../app/appName";
import { useCommand } from "../app/commands";
import { useApp } from "../app/context";
import { JoinPolicy } from "../app/JoinPolicy";
import { optimisticPages } from "../app/optimistic";
import { memberName, useGrantsOf, useMembersById } from "../app/people";
import { keys, memberFilter, queries, useCurrentTenant } from "../app/queries";
import { ErrorState, Forbidden, LoadingRows, PageHeader, errorText, formatDate } from "../app/states";
import { ApiError } from "../lib/api";
import { TENANT_ROLES, type Grant, type Invitation, type Member, type TenantRole } from "../lib/types";
import { Avatar, Badge, Button, Checkbox, ConfirmDialog, DataTable, DescriptionList, Dialog, EmptyState, FilterBar, InfiniteList, Select, StatusBadge, useToast, type Column, type FilterField, type RowAction } from "../ui";
import { InviteDialog, LinkDialog } from "./InviteDialog";
import { ManageMember } from "./ManageMember";
import { usePageSearch } from "./usePageSearch";
import { VIRTUAL_ABOVE, VirtualTable } from "./VirtualTable";

interface MembersSearch {
  q?: string;
  role?: string;
  status?: string;
  source?: string;
  /** The member whose panel is open. */
  member?: string;
}

const MANAGER_FILTERS: FilterField[] = [
  { type: "select", name: "role", label: "Role", options: [{ value: "", label: "Any role" }, ...TENANT_ROLES.map((r) => ({ value: r, label: r }))] },
  { type: "select", name: "status", label: "Status", options: [{ value: "", label: "Any status" }, { value: "active", label: "active" }, { value: "deactivated", label: "deactivated" }] },
];

/** What a change of role means, asked before it is saved: a select says "change" for an arrow key too. */
function roleQuestion(m: Member, role: TenantRole, own: boolean): { title: string; text: string } {
  if (own) return { title: "Change your own role?", text: `You become ${role === "member" ? "a member and lose this page's controls and the admin pages" : `an ${role} and lose what only owners may do`}. You cannot take it back yourself.` };
  const name = memberName(m);
  if (role === "owner") return { title: `Make ${name} an owner?`, text: "Owners can do everything here: delete the organisation, and make or remove other owners." };
  if (role === "admin") return { title: `Make ${name} an admin?`, text: "Admins manage people, access to apps and settings." };
  return { title: `Make ${name} a member?`, text: "They can no longer manage this organisation. The roles they were given in apps stay." };
}

export function MembersPage() {
  const { ep } = useApp();
  const { tid, canManage, isOwner, meId } = useCurrentTenant();
  const qc = useQueryClient();
  const toast = useToast();
  const [search, setSearch] = usePageSearch<MembersSearch>();
  const [removing, setRemoving] = useState<Member | null>(null);
  const [inviting, setInviting] = useState(false);
  const [sent, setSent] = useState<Invitation | null>(null);
  const [changing, setChanging] = useState<{ member: Member; role: TenantRole } | null>(null);
  const filter = memberFilter(search);
  const members = useInfiniteQuery({ ...queries.members(ep, tid, filter), placeholderData: keepPreviousData });
  const pages = members.data?.pages ?? [];
  const listed = pages.flatMap((p) => p.items);
  // the member the address names may be on no page read so far
  const named = search.member && members.isSuccess && !listed.some((m) => m.user_id === search.member) ? [search.member] : [];
  const byId = useMembersById(tid, named.length ? [named] : []).byId;
  const open = listed.find((m) => m.user_id === search.member) ?? (named.length ? byId.get(named[0]!) : undefined) ?? null;
  // the app roles of the people shown, a page at a time
  const grants = useGrantsOf(tid, [...pages.map((p) => p.items.map((m) => m.user_id)), named].filter((ids) => ids.length));
  const appName = useAppName();
  const tenantApps = useQuery(queries.tenantApps(ep, tid));
  const apps = useQuery(queries.apps(ep));
  const tenant = useQuery({ ...queries.tenant(ep, tid), enabled: canManage });
  // the labels of sign-up links, for "joined by sign-up link (label)"; owners and admins only
  const links = useQuery({ ...queries.signupLinks(ep, tid), enabled: canManage });
  const linkLabel = (id: string | null | undefined) => links.data?.items.find((l) => l.id === id)?.label;
  useCommand({ id: "member.invite", label: "Invite people", run: () => setInviting(true), when: canManage });

  const rolesOf = (uid: string) => (grants.get(uid) ?? []).map((g) => `${appName(g.app)}: ${g.role}`);

  /** How many apps a person can open: those they hold a role in, and for an owner those with an owner role. */
  const appCount = useMemo(() => {
    const enabled = tenantApps.data && new Set(tenantApps.data.filter((a) => a.status === "enabled").map((a) => a.app));
    const owned = (apps.data ?? []).filter((a) => a.manifest?.owner_role && enabled?.has(a.slug)).map((a) => a.slug);
    // until the organisation has moved to access only through roles, its admins hold the owner roles too
    const adminsToo = tenant.data?.access?.changed_at === null;
    return (m: Member, roles: Grant[]) => {
      const held = new Set(roles.filter((g) => !enabled || enabled.has(g.app)).map((g) => g.app));
      if (m.tenant_role === "owner" || (adminsToo && m.tenant_role === "admin")) owned.forEach((a) => held.add(a));
      return m.status === "active" ? held.size : 0;
    };
  }, [tenantApps.data, apps.data, tenant.data]);

  const changeRole = useMutation({
    mutationFn: ({ uid, role }: { uid: string; role: TenantRole }) => ep.setMemberRole(tid, uid, role),
    onSuccess: (m) => {
      setChanging(null);
      void optimisticPages<Member>(qc, keys.members(tid), { update: (x) => (x.user_id === m.user_id ? { ...x, tenant_role: m.tenant_role } : x) }).then(() => qc.invalidateQueries({ queryKey: keys.members(tid) }));
      toast.success(`${memberName(m)} is now ${m.tenant_role}`);
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: keys.tenants });
    },
  });

  const remove = useMutation({
    mutationFn: (m: Member) => ep.removeMember(tid, m.user_id),
    onSuccess: (_r, m) => {
      setRemoving(null);
      void optimisticPages<Member>(qc, keys.members(tid), { remove: (x) => x.user_id === m.user_id }).then(() => qc.invalidateQueries({ queryKey: keys.members(tid) }));
      for (const queryKey of [keys.grants(tid), keys.tenantApps(tid), keys.entitlements(tid)]) void qc.invalidateQueries({ queryKey });
      toast.success(m.user_id === meId ? "You left the organisation" : `${memberName(m)} was removed`);
      if (m.user_id === meId) void qc.invalidateQueries({ queryKey: keys.tenants });
    },
  });

  // a refusal belongs to the question it answered
  const ask = (to: { member: Member; role: TenantRole }) => {
    changeRole.reset();
    setChanging(to);
  };
  const askRemove = (m: Member) => {
    remove.reset();
    setRemoving(m);
  };

  const lockedFor = (m: Member) => !canManage || (m.tenant_role === "owner" && !isOwner);
  const manageable = (m: Member) => m.user_id !== meId && !lockedFor(m);

  const columns: Column<Member>[] = [
    {
      id: "member",
      header: "Member",
      priority: 1,
      cell: (m) => (
        <div className="flex min-w-0 items-center gap-2.5 py-1">
          <Avatar name={memberName(m)} id={m.user_id} />
          <div className="min-w-0">
            <div className="flex flex-wrap items-center gap-1.5 font-medium break-words text-fg">
              {memberName(m)}
              {m.user_id === meId ? <Badge>you</Badge> : null}
              {m.status !== "active" ? <StatusBadge kind="user" status={m.status} /> : null}
              {m.source === "signup" ? <Badge tone="accent">joined by sign-up link{linkLabel(m.signup_link_id) ? ` (${linkLabel(m.signup_link_id)})` : ""}</Badge> : null}
            </div>
            {m.display_name && m.email ? <div className="text-small break-all text-fg-muted">{m.email}</div> : null}
          </div>
        </div>
      ),
    },
    {
      id: "role",
      header: "Role",
      className: "sm:w-36",
      cell: (m) =>
        lockedFor(m) ? (
          <Badge tone={m.tenant_role === "owner" ? "accent" : "neutral"}>{m.tenant_role}</Badge>
        ) : (
          <Select aria-label={`Role of ${memberName(m)}`} value={m.tenant_role} onChange={(e) => ask({ member: m, role: e.target.value as TenantRole })} className="w-32">
            {TENANT_ROLES.map((r) => (
              <option key={r} value={r} disabled={r === "owner" && !isOwner}>
                {r}
              </option>
            ))}
          </Select>
        ),
    },
    {
      id: "apps",
      header: "App roles",
      cell: (m) => (
        <div className="flex flex-wrap gap-1 max-sm:justify-end">
          {[...new Set(rolesOf(m.user_id))].map((r) => (
            <Badge key={r}>{r}</Badge>
          ))}
          {!grants.get(m.user_id)?.length ? <span className="text-small text-fg-subtle">—</span> : null}
        </div>
      ),
    },
    {
      id: "access",
      header: "App access",
      className: "sm:w-28",
      cell: (m) => {
        const roles = grants.get(m.user_id);
        if (!roles) return <span className="text-small text-fg-subtle">—</span>;
        const n = appCount(m, roles);
        return n ? <span className="text-small whitespace-nowrap text-fg">{n === 1 ? "1 app" : `${n} apps`}</span> : <Badge tone="warning">none</Badge>;
      },
    },
    { id: "joined", header: "Joined", className: "text-fg-muted sm:whitespace-nowrap", cell: (m) => formatDate(m.joined_at) },
  ];

  const actions = (m: Member): RowAction[] => [
    ...(manageable(m) ? [{ label: "Manage", onSelect: () => setSearch({ member: m.user_id }) }] : []),
    ...(m.user_id === meId || !lockedFor(m) ? [{ label: m.user_id === meId ? "Leave" : "Remove", danger: true, onSelect: () => askRemove(m) }] : []),
  ];

  const filtered = !!(filter.q || filter.role || filter.status || filter.source);
  const count = pages[0]?.count;
  const showEveryone = <Button onClick={() => setSearch({ q: undefined, role: undefined, status: undefined, source: undefined })}>Show everyone</Button>;
  const question = changing && roleQuestion(changing.member, changing.role, changing.member.user_id === meId);

  return (
    <>
      <PageHeader
        title="Members"
        description="People in this organisation and their organisation role. App roles are managed under App access."
        actions={
          canManage ? (
            <Button variant="primary" icon={<UserPlus aria-hidden className="size-4" />} onClick={() => setInviting(true)}>
              Invite people
            </Button>
          ) : undefined
        }
      />
      {canManage ? <JoinPolicy /> : null}
      {listed.length || (members.data && filtered) ? (
        <>
          <FilterBar
            fields={[{ type: "search", name: "q", label: "Search members", placeholder: "Search by name or email" }, ...(canManage ? MANAGER_FILTERS : [])]}
            values={{ q: search.q, ...(canManage ? { role: search.role, status: search.status } : {}) }}
            onChange={(v) => setSearch({ q: v.q, role: v.role, status: v.status })}
          />
          {search.source === "signup" || links.data?.items.length || listed.some((m) => m.source === "signup") ? (
            <Checkbox
              className="mb-3"
              label="Only people who joined by sign-up link"
              checked={search.source === "signup"}
              onChange={(e) => setSearch({ source: e.target.checked ? "signup" : undefined })}
            />
          ) : null}
          {members.hasNextPage && count ? (
            <p className="mb-2 text-small text-fg-muted">
              {listed.length} of {count} people
            </p>
          ) : null}
        </>
      ) : null}
      <InfiniteList
        query={members}
        items={(d) => d.pages.flatMap((p) => p.items)}
        skeleton={<LoadingRows />}
        renderError={(e, retry) => (
          <>
            {e instanceof ApiError && e.forbidden ? <Forbidden error={e} what="see the member list" /> : <ErrorState error={e} onRetry={retry} extra={filtered ? showEveryone : undefined} />}
          </>
        )}
        empty={
          filtered ? (
            <EmptyState icon={<Search />} title="No one matches" action={showEveryone}>
              Try another name or email.
            </EmptyState>
          ) : (
            <EmptyState illustration="people" title="No members yet" ask="empty" />
          )
        }
      >
        {(rows) =>
          rows.length > VIRTUAL_ABOVE ? (
            <VirtualTable label="Members" columns={columns} rows={rows} rowKey={(m) => m.user_id} actions={actions} />
          ) : (
            <DataTable label="Members" columns={columns} rows={rows} rowKey={(m) => m.user_id} rowName={memberName} actions={actions} inlineActions={2} />
          )
        }
      </InfiniteList>
      <ManageMember tid={tid} member={open && manageable(open) ? open : null} onClose={() => setSearch({ member: undefined })} />
      {/* someone found by name whom this person cannot manage: what is known of them, to read */}
      <Dialog
        variant="sheet"
        open={!!open && !manageable(open)}
        onClose={() => setSearch({ member: undefined })}
        title={open ? memberName(open) : ""}
        description={open?.email ?? undefined}
        footer={<Button onClick={() => setSearch({ member: undefined })}>Done</Button>}
      >
        {open ? (
          <DescriptionList
            className="rounded-md border border-border"
            items={[
              { label: "Role", value: open.tenant_role },
              { label: "Status", value: open.status },
              { label: "App roles", value: rolesOf(open.user_id).join(", ") || "—" },
              { label: "Joined", value: formatDate(open.joined_at) },
            ]}
          />
        ) : null}
      </Dialog>
      {canManage ? (
        <InviteDialog
          open={inviting}
          onClose={() => setInviting(false)}
          onSent={(inv) => {
            setInviting(false);
            setSent(inv);
          }}
        />
      ) : null}
      <LinkDialog inv={sent} onClose={() => setSent(null)} />
      <ConfirmDialog
        open={changing !== null}
        onClose={() => setChanging(null)}
        onConfirm={() => changing && changeRole.mutate({ uid: changing.member.user_id, role: changing.role })}
        loading={changeRole.isPending}
        title={question?.title ?? ""}
        description={question?.text ?? ""}
        confirmLabel="Change role"
        error={changeRole.error ? errorText(changeRole.error) : null}
      />
      <ConfirmDialog
        open={removing !== null}
        onClose={() => setRemoving(null)}
        onConfirm={() => removing && remove.mutate(removing)}
        loading={remove.isPending}
        error={remove.error ? errorText(remove.error) : null}
        danger
        title={removing?.user_id === meId ? "Leave this organisation?" : `Remove ${removing ? memberName(removing) : ""}?`}
        description={
          removing?.user_id === meId
            ? "You lose access to its apps straight away. An admin can invite you again."
            : "They lose access to this organisation's apps at their next sign-in or token refresh. Their app roles here are revoked."
        }
        confirmLabel={removing?.user_id === meId ? "Leave" : "Remove"}
      />
    </>
  );
}
