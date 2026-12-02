// SPDX-License-Identifier: Apache-2.0
import { useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Search, UserPlus } from "lucide-react";
import { useCommand } from "../app/commands";
import { useApp } from "../app/context";
import { JoinPolicy } from "../app/JoinPolicy";
import { optimisticList } from "../app/optimistic";
import { keys, queries, useCurrentTenant } from "../app/queries";
import { PageHeader, QueryView, errorText, formatDate } from "../app/states";
import { TENANT_ROLES, type Invitation, type Member, type TenantRole } from "../lib/types";
import { Avatar, Badge, Button, Checkbox, ConfirmDialog, DataTable, DescriptionList, Dialog, EmptyState, FilterBar, Select, StatusBadge, useToast, type Column, type FilterField, type RowAction } from "../ui";
import { InviteDialog, LinkDialog } from "./InviteDialog";
import { ManageMember } from "./ManageMember";
import { usePageSearch } from "./usePageSearch";
import { VIRTUAL_ABOVE, VirtualTable } from "./VirtualTable";

export function memberName(m: Pick<Member, "display_name" | "email" | "user_id">): string {
  return m.display_name || m.email || m.user_id.slice(0, 8);
}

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

export function MembersPage() {
  const { ep } = useApp();
  const { tid, canManage, isOwner, meId } = useCurrentTenant();
  const qc = useQueryClient();
  const toast = useToast();
  const [search, setSearch] = usePageSearch<MembersSearch>();
  const [removing, setRemoving] = useState<Member | null>(null);
  const [inviting, setInviting] = useState(false);
  const [sent, setSent] = useState<Invitation | null>(null);
  const members = useQuery(queries.members(ep, tid));
  const grants = useQuery(queries.grants(ep, tid));
  const tenantApps = useQuery(queries.tenantApps(ep, tid));
  const apps = useQuery(queries.apps(ep));
  const tenant = useQuery({ ...queries.tenant(ep, tid), enabled: canManage });
  // the labels of sign-up links, for "joined by sign-up link (label)"; owners and admins only
  const links = useQuery({ ...queries.signupLinks(ep, tid), enabled: canManage });
  const linkLabel = (id: string | null | undefined) => links.data?.items.find((l) => l.id === id)?.label;
  useCommand({ id: "member.invite", label: "Invite people", run: () => setInviting(true), when: canManage });

  const rolesByUser = useMemo(() => {
    const m = new Map<string, string[]>();
    for (const g of grants.data ?? []) {
      if (g.status !== "active") continue;
      m.set(g.subject_id, [...(m.get(g.subject_id) ?? []), `${g.app}: ${g.role}`]);
    }
    return m;
  }, [grants.data]);

  /** How many apps a person can open: those they hold a role in, and for an owner those with an owner role. */
  const appCount = useMemo(() => {
    if (!grants.data) return null;
    const enabled = tenantApps.data && new Set(tenantApps.data.filter((a) => a.status === "enabled").map((a) => a.app));
    const owned = (apps.data ?? []).filter((a) => a.manifest?.owner_role && enabled?.has(a.slug)).map((a) => a.slug);
    // until the organisation has moved to access only through roles, its admins hold the owner roles too
    const adminsToo = tenant.data?.access?.changed_at === null;
    return (m: Member) => {
      const held = new Set(grants.data.filter((g) => g.status === "active" && g.subject_id === m.user_id && (!enabled || enabled.has(g.app))).map((g) => g.app));
      if (m.tenant_role === "owner" || (adminsToo && m.tenant_role === "admin")) owned.forEach((a) => held.add(a));
      return m.status === "active" ? held.size : 0;
    };
  }, [grants.data, tenantApps.data, apps.data, tenant.data]);

  const changeRole = useMutation({
    mutationFn: ({ uid, role }: { uid: string; role: TenantRole }) => ep.setMemberRole(tid, uid, role),
    onMutate: ({ uid, role }) => optimisticList<Member>(qc, keys.members(tid), { update: (m) => (m.user_id === uid ? { ...m, tenant_role: role } : m) }),
    onError: (e, _v, rollback) => {
      rollback?.();
      toast.error("Couldn't change the role", errorText(e));
    },
    onSuccess: (m) => toast.success(`${memberName(m)} is now ${m.tenant_role}`),
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: keys.members(tid), exact: true });
      void qc.invalidateQueries({ queryKey: keys.tenants });
    },
  });

  const remove = useMutation({
    mutationFn: (m: Member) => ep.removeMember(tid, m.user_id),
    onSuccess: (_r, m) => {
      setRemoving(null);
      qc.setQueryData<Member[]>(keys.members(tid), (ms) => ms?.filter((x) => x.user_id !== m.user_id));
      void qc.invalidateQueries({ queryKey: keys.grants(tid) });
      toast.success(m.user_id === meId ? "You left the organisation" : `${memberName(m)} was removed`);
      if (m.user_id === meId) void qc.invalidateQueries({ queryKey: keys.tenants });
    },
    onError: (e) => toast.error("Couldn't remove", errorText(e)),
  });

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
          <Select aria-label={`Role of ${memberName(m)}`} value={m.tenant_role} onChange={(e) => changeRole.mutate({ uid: m.user_id, role: e.target.value as TenantRole })} className="w-32">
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
          {(rolesByUser.get(m.user_id) ?? []).map((r) => (
            <Badge key={r}>{r}</Badge>
          ))}
          {!rolesByUser.get(m.user_id) ? <span className="text-small text-fg-subtle">—</span> : null}
        </div>
      ),
    },
    {
      id: "access",
      header: "App access",
      className: "sm:w-28",
      cell: (m) => {
        if (!appCount) return <span className="text-small text-fg-subtle">—</span>;
        const n = appCount(m);
        return n ? <span className="text-small whitespace-nowrap text-fg">{n === 1 ? "1 app" : `${n} apps`}</span> : <Badge tone="warning">none</Badge>;
      },
    },
    { id: "joined", header: "Joined", className: "text-fg-muted sm:whitespace-nowrap", cell: (m) => formatDate(m.joined_at) },
  ];

  const actions = (m: Member): RowAction[] => [
    ...(manageable(m) ? [{ label: "Manage", onSelect: () => setSearch({ member: m.user_id }) }] : []),
    ...(m.user_id === meId || !lockedFor(m) ? [{ label: m.user_id === meId ? "Leave" : "Remove", danger: true, onSelect: () => setRemoving(m) }] : []),
  ];

  const open = members.data?.find((m) => m.user_id === search.member) ?? null;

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
      <QueryView query={members} forbidden="see the member list">
        {(list) => {
          const needle = (search.q ?? "").trim().toLowerCase();
          // role and status are offered to those who manage; an address with them filters for anyone
          const shown = list.filter(
            (m) =>
              (!needle || `${m.display_name ?? ""} ${m.email ?? ""}`.toLowerCase().includes(needle)) &&
              (!search.role || m.tenant_role === search.role) &&
              (!search.status || m.status === search.status) &&
              (search.source !== "signup" || m.source === "signup"),
          );
          if (list.length === 0) return <EmptyState illustration="people" title="No members yet" ask="empty" />;
          return (
            <>
              <FilterBar
                fields={[{ type: "search", name: "q", label: "Search members", placeholder: "Search by name or email" }, ...(canManage ? MANAGER_FILTERS : [])]}
                values={{ q: search.q, ...(canManage ? { role: search.role, status: search.status } : {}) }}
                onChange={(v) => setSearch({ q: v.q, role: v.role, status: v.status })}
              />
              {search.source === "signup" || list.some((m) => m.source === "signup") ? (
                <Checkbox
                  className="mb-3"
                  label="Only people who joined by sign-up link"
                  checked={search.source === "signup"}
                  onChange={(e) => setSearch({ source: e.target.checked ? "signup" : undefined })}
                />
              ) : null}
              {shown.length === 0 ? (
                <EmptyState icon={<Search />} title="No one matches" action={<Button onClick={() => setSearch({ q: undefined, role: undefined, status: undefined, source: undefined })}>Show everyone</Button>}>
                  Try another name or email.
                </EmptyState>
              ) : shown.length > VIRTUAL_ABOVE ? (
                <VirtualTable label="Members" columns={columns} rows={shown} rowKey={(m) => m.user_id} actions={actions} />
              ) : (
                <DataTable label="Members" columns={columns} rows={shown} rowKey={(m) => m.user_id} rowName={memberName} actions={actions} inlineActions={2} />
              )}
            </>
          );
        }}
      </QueryView>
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
              { label: "App roles", value: rolesByUser.get(open.user_id)?.join(", ") ?? "—" },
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
        open={removing !== null}
        onClose={() => setRemoving(null)}
        onConfirm={() => removing && remove.mutate(removing)}
        loading={remove.isPending}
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
