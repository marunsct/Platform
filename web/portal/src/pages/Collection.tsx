// SPDX-License-Identifier: Apache-2.0
// One role collection, /t/<id>/collections/<collection id>: its roles, its people and groups, and what uses it
// (docs/review/2026-11-30-portals-roles-linking.md §2.6, screen R2).
import { useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AppWindow, ChevronRight, Ellipsis, Link2, Mail, Pencil, Plus, Users } from "lucide-react";
import { AdminPage } from "../app/AdminPage";
import { accessChanged, APPLYING_MS, ChipPicker, collectionKeys, fullAccess, itemKey, itemWords, people, sendItem, useEnabledApps, type EnabledApp } from "../app/collections";
import { useApp } from "../app/context";
import { AppIcon } from "../app/Launcher";
import { memberName, useMemberSearch } from "../app/people";
import { keys, queries, useCurrentTenant } from "../app/queries";
import { LoadingRows, PageHeader, QueryView, errorText, formatDate } from "../app/states";
import { ApiError } from "../lib/api";
import { everyPage } from "../lib/endpoints";
import type { Invitation, RoleCollection, RoleCollectionAssignment, RoleCollectionItem, RoleCollectionPatch, Workspace } from "../lib/types";
import { Badge, Button, Card, Checkbox, Combobox, ConfirmDialog, DataTable, EmptyState, Field, FormDialog, IconButton, InlineAlert, Input, Menu, MenuItem, StatusBadge, Switch, Tabs, Tooltip, useToast, type Column } from "../ui";
import { NameFields } from "./Collections";
import { usePageSearch } from "./usePageSearch";
import { VIRTUAL_ABOVE, VirtualTable } from "./VirtualTable";

type TabID = "roles" | "people" | "groups" | "used";
const TABS: { id: TabID; label: string }[] = [
  { id: "roles", label: "Roles" },
  { id: "people", label: "People" },
  { id: "groups", label: "Directory groups" },
  { id: "used", label: "Used by" },
];

/** A change to the collection, with the version it was read at. */
function usePatch(c: RoleCollection, done: (saved: RoleCollection) => void, failed?: (message: string) => void) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: (patch: RoleCollectionPatch) => ep.updateRoleCollection(c.tenant_id, c.id, patch, c.version),
    onSuccess: (saved) => {
      qc.setQueryData(collectionKeys.one(c.tenant_id, c.id), saved);
      accessChanged(qc, c.tenant_id);
      done(saved);
    },
    onError: (e) => {
      const stale = e instanceof ApiError && e.status === 412;
      if (stale) void qc.invalidateQueries({ queryKey: collectionKeys.all(c.tenant_id) });
      const message = stale ? "Someone else changed this collection meanwhile. Check it and save again." : errorText(e);
      if (failed) failed(message);
      else toast.error("Couldn't save the collection", message);
    },
  });
}

const saidSaved = (c: RoleCollection) => (c.state === "applying" ? "Saved: the change is being applied" : "Collection saved");

// --- Roles ---

/** What saving would do: "adds builder in AgentCanvas for 12 people; removes viewer in Notes for 12 people". */
export function changeWords(before: RoleCollectionItem[], after: RoleCollectionItem[], n: number, words: (i: RoleCollectionItem) => string): string {
  const was = new Set(before.map(itemKey));
  const is = new Set(after.map(itemKey));
  return [
    ...after.filter((i) => !was.has(itemKey(i))).map((i) => `adds ${words(i)} for ${people(n)}`),
    ...before.filter((i) => !is.has(itemKey(i))).map((i) => `removes ${words(i)} for ${people(n)}`),
  ].join("; ");
}

function AppRoleCard({ app, items, workspaces, disabled, onChange }: { app: EnabledApp; items: RoleCollectionItem[]; workspaces: Workspace[]; disabled: boolean; onChange: (items: RoleCollectionItem[]) => void }) {
  // the field is in the manifest, not in the portal's type of it
  const scoped = !!(app.manifest?.tenancy as { workspace_scoped?: boolean } | undefined)?.workspace_scoped;
  const where = [{ value: "", label: "Whole organisation" }, ...workspaces.filter((w) => w.status === "active").map((w) => ({ value: w.id, label: w.name }))];
  return (
    <Card role="group" aria-label={app.name} className="p-4">
      <div className="mb-3 flex items-center gap-2.5">
        <AppIcon item={{ app: app.slug, name: app.name, icon: app.manifest?.launch?.icon }} size="row" />
        <h2 className="text-heading break-words text-fg">{app.name}</h2>
      </div>
      {app.roles.length === 0 ? <p className="text-small text-fg-muted">This app has no roles.</p> : null}
      <ul className="flex flex-col gap-3">
        {app.roles.map((r) => {
          const mine = items.filter((i) => i.app === app.slug && i.role === r.name);
          return (
            <li key={r.name} className="flex flex-wrap items-start justify-between gap-x-4 gap-y-2">
              <div className="flex min-w-0 flex-1 basis-56 flex-wrap items-start gap-2">
                <Checkbox
                  label={r.name}
                  description={r.description ?? undefined}
                  checked={mine.length > 0}
                  disabled={disabled}
                  onChange={(e) => onChange(e.target.checked ? [...items, { app: app.slug, role: r.name }] : items.filter((i) => !mine.includes(i)))}
                />
                {fullAccess(app, r) ? <Badge tone="warning">full access</Badge> : null}
              </div>
              {mine.length && (scoped || mine.some((i) => i.workspace_id)) ? (
                <div className="flex w-60 max-w-full flex-col gap-2">
                  {mine.map((item) => (
                    <div key={itemKey(item)} className="flex items-center gap-2">
                      <span className="text-small text-fg-muted">In</span>
                      <Combobox
                        aria-label={`In, for ${r.name} in ${app.name}`}
                        className="min-w-0 flex-1"
                        options={where}
                        disabled={disabled}
                        value={item.workspace_id ?? ""}
                        onChange={(w) => onChange(items.map((i) => (i === item ? { app: i.app, role: i.role, ...(w ? { workspace_id: w } : {}) } : i)))}
                      />
                    </div>
                  ))}
                </div>
              ) : null}
            </li>
          );
        })}
      </ul>
    </Card>
  );
}

function RolesTab({ c, draft, setDraft }: { c: RoleCollection; draft: RoleCollectionItem[] | null; setDraft: (d: RoleCollectionItem[] | null) => void }) {
  const { ep } = useApp();
  const { canManage } = useCurrentTenant();
  const toast = useToast();
  const apps = useEnabledApps(c.tenant_id, true);
  const all = useQuery(queries.apps(ep));
  const workspaces = useQuery(queries.workspaces(ep, c.tenant_id));
  const [error, setError] = useState("");
  const save = usePatch(
    c,
    (saved) => {
      setDraft(null);
      toast.success(saidSaved(saved));
    },
    setError,
  );
  const items = draft ?? c.items;
  const change = (next: RoleCollectionItem[]) => {
    setError("");
    const same = next.length === c.items.length && new Set([...next, ...c.items].map(itemKey)).size === next.length;
    setDraft(same ? null : next);
  };
  if (apps.pending) return <LoadingRows />;
  const appName = (slug: string) => all.data?.find((a) => a.slug === slug)?.name ?? slug;
  const enabled = new Set(apps.list.map((a) => a.slug));
  const off = (all.data ?? []).filter((a) => !enabled.has(a.slug));
  const said = draft ? changeWords(c.items, draft, c.people, (i) => itemWords(i, appName, workspaces.data)) : "";
  return (
    <div className="flex flex-col gap-3">
      {apps.list.length === 0 ? (
        <EmptyState icon={<AppWindow />} title="No app is enabled here" ask="empty">
          Enable an app under App access, then choose its roles.
        </EmptyState>
      ) : (
        apps.list.map((a) => <AppRoleCard key={a.slug} app={a} items={items} workspaces={workspaces.data ?? []} disabled={!canManage} onChange={change} />)
      )}
      {off.length ? (
        <details className="group">
          <summary className="inline-flex cursor-pointer list-none items-center gap-1 rounded-sm text-small font-medium text-accent-text">
            <ChevronRight aria-hidden className="size-3.5 transition-transform group-open:rotate-90" />
            Not enabled here
          </summary>
          <ul className="mt-2 flex flex-col gap-2 text-body text-fg-muted">
            {off.map((a) => (
              <li key={a.slug}>
                {a.name}
                {items
                  .filter((i) => i.app === a.slug)
                  .map((i) => (
                    <span key={itemKey(i)} className="ml-3 inline-flex items-center gap-2">
                      <Badge>{i.role}</Badge>
                      {canManage ? (
                        <Button size="sm" variant="danger-ghost" aria-label={`Remove ${i.role} in ${a.name}`} onClick={() => change(items.filter((x) => x !== i))}>
                          Remove
                        </Button>
                      ) : null}
                    </span>
                  ))}
              </li>
            ))}
          </ul>
        </details>
      ) : null}
      {draft ? (
        <div role="region" aria-label="Unsaved changes" className="sticky bottom-3 z-10 flex flex-wrap items-center gap-3 rounded-md border border-border-strong bg-bg-elevated p-3 shadow-2">
          <div className="min-w-0 flex-1 basis-60">
            <p className="text-body break-words text-fg">{said.charAt(0).toUpperCase() + said.slice(1)}.</p>
            {error ? (
              <p role="alert" className="text-small text-danger">
                {error}
              </p>
            ) : null}
          </div>
          <Button
            onClick={() => {
              setError("");
              setDraft(null);
            }}
          >
            Cancel
          </Button>
          <Button variant="primary" loading={save.isPending} onClick={() => save.mutate({ items: draft.map(sendItem) })}>
            Save
          </Button>
        </div>
      ) : null}
    </div>
  );
}

// --- People and directory groups ---

/** The people a dialog adds: those named, or everyone. */
type Chosen = string[] | "all";
/** The most people one request names. */
const MOST_NAMED = 1000;

/** Gives and takes the collection. */
function useAssignments(c: RoleCollection) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const tid = c.tenant_id;
  const list = useQuery({
    queryKey: collectionKeys.assignments(tid, c.id),
    queryFn: () => ep.collectionAssignments(tid, c.id),
    refetchInterval: c.state === "applying" ? APPLYING_MS : false,
  });
  const assign = useMutation({
    mutationFn: (group: string) => ep.assignRoleCollection(tid, c.id, { group }),
    onSettled: () => accessChanged(qc, tid),
  });
  const assignMany = useMutation({
    mutationFn: (to: Chosen) => ep.assignRoleCollectionMany(tid, c.id, to === "all" ? { all_members: true } : { user_ids: to }),
    onSettled: () => accessChanged(qc, tid),
  });
  const unassign = useMutation({
    mutationFn: async (ids: string[]) => {
      for (const id of ids) await ep.unassignRoleCollection(tid, c.id, id);
    },
    onSettled: () => accessChanged(qc, tid),
  });
  return { list, assign, assignMany, unassign };
}

const personName = (a: RoleCollectionAssignment) => a.display_name || a.email || a.user_id?.slice(0, 8) || "";
const SOURCE: Record<RoleCollectionAssignment["source"], string> = { manual: "by hand", invitation: "invitation", signup_link: "sign-up link", directory: "directory group" };
const sourceWords = (a: RoleCollectionAssignment) => (a.source === "directory" && a.group ? `group (${a.group})` : SOURCE[a.source]);

function AddPeople({ c, held, open, onClose, onAdd, loading }: { c: RoleCollection; held: Set<string>; open: boolean; onClose: () => void; onAdd: (to: Chosen, done: () => void, failed: (m: string) => void) => void; loading: boolean }) {
  const found = useMemberSearch(c.tenant_id, open);
  const [chosen, setChosen] = useState<Chosen>([]);
  // what the chosen are called: the options change as one types
  const [names, setNames] = useState<ReadonlyMap<string, string>>(new Map());
  const [error, setError] = useState("");
  const close = () => {
    setChosen([]);
    setError("");
    onClose();
  };
  return (
    <FormDialog
      open={open}
      onClose={close}
      title={`Add people to ${c.name}`}
      description="They get its roles at once."
      submitLabel="Add"
      loading={loading}
      error={error || undefined}
      onSubmit={() => {
        setError("");
        if (!chosen.length) return setError("Choose at least one person.");
        if (chosen.length > MOST_NAMED) return setError(`Choose at most ${MOST_NAMED} people at a time.`);
        onAdd(chosen, close, setError);
      }}
    >
      {chosen === "all" ? (
        <>
          <p className="text-body text-fg">
            Every active member{found.total === undefined ? "" : `: ${people(found.total)}`}. Those who were given it already stay as they are, and people who join later do not get it.
          </p>
          <div>
            <Button size="sm" onClick={() => setChosen([])}>
              Choose people instead
            </Button>
          </div>
        </>
      ) : (
        <>
          <ChipPicker
            label="People"
            addLabel="Find a person"
            placeholder="Add a person…"
            empty="No member matches."
            autoFocus
            options={found.members.map((m) => ({
              value: m.user_id,
              label: memberName(m),
              description: held.has(m.user_id) ? "Was given it already" : m.display_name && m.email ? m.email : undefined,
              disabled: held.has(m.user_id),
            }))}
            search={found.search}
            names={names}
            value={chosen}
            onChange={(ids) => {
              setNames(new Map([...names, ...found.members.map((m) => [m.user_id, memberName(m)] as const)]));
              setChosen(ids);
            }}
          />
          {found.total ? (
            <div>
              <Button size="sm" onClick={() => setChosen("all")}>
                Choose all members ({found.total})
              </Button>
            </div>
          ) : null}
        </>
      )}
    </FormDialog>
  );
}

function PeopleTab({ c }: { c: RoleCollection }) {
  const { canManage } = useCurrentTenant();
  const toast = useToast();
  const { list, assignMany, unassign } = useAssignments(c);
  const [adding, setAdding] = useState(false);
  const [chosen, setChosen] = useState<Set<string>>(new Set());
  const [removing, setRemoving] = useState<RoleCollectionAssignment[]>([]);
  const remove = () =>
    unassign.mutate(
      removing.map((a) => a.id),
      {
        onSuccess: () => {
          toast.success(removing.length === 1 ? `${personName(removing[0]!)} was removed` : `${people(removing.length)} removed`);
          setChosen(new Set());
        },
        onError: (e) => toast.error("Couldn't remove", errorText(e)),
        onSettled: () => setRemoving([]),
      },
    );
  // everyone who holds it through one group has that group's assignment id
  const rowKey = (a: RoleCollectionAssignment) => (a.through_group ? `${a.id} ${a.user_id}` : a.id);
  const columns: Column<RoleCollectionAssignment>[] = [
    {
      id: "person",
      header: "Person",
      priority: 1,
      cell: (a) => (
        <div className="flex items-center gap-2.5 py-1">
          {canManage && !a.through_group ? (
            <input
              type="checkbox"
              className="size-4 shrink-0 accent-accent"
              aria-label={`Select ${personName(a)}`}
              checked={chosen.has(a.id)}
              onChange={(e) => {
                const next = new Set(chosen);
                if (e.target.checked) next.add(a.id);
                else next.delete(a.id);
                setChosen(next);
              }}
            />
          ) : null}
          <div className="min-w-0">
            <div className="font-medium break-words text-fg">{personName(a)}</div>
            {a.display_name && a.email ? <div className="text-small break-all text-fg-muted">{a.email}</div> : null}
          </div>
        </div>
      ),
    },
    { id: "how", header: "How", cell: (a) => <Badge>{sourceWords(a)}</Badge> },
    { id: "since", header: "Since", className: "text-fg-muted sm:whitespace-nowrap", cell: (a) => formatDate(a.created_at) },
    {
      id: "remove",
      header: "",
      label: "Remove",
      align: "right",
      cell: (a) =>
        a.through_group ? (
          <Tooltip label={`Held through ${a.group ? `the directory group ${a.group}` : "a directory group"}: take them out of the group, or remove the group.`}>
            <span tabIndex={0} className="rounded-sm text-small text-fg-muted">
              Through a group
            </span>
          </Tooltip>
        ) : canManage ? (
          <Button size="sm" variant="danger-ghost" aria-label={`Remove ${personName(a)}`} onClick={() => setRemoving([a])}>
            Remove
          </Button>
        ) : null,
    },
  ];
  return (
    <QueryView query={list} forbidden="see who holds a collection">
      {(all) => {
        const rows = all.filter((a) => a.subject === "user");
        // held through a group: the group is removed, not the person
        const direct = rows.filter((a) => !a.through_group);
        const selected = direct.filter((a) => chosen.has(a.id));
        const groups = all.length - rows.length;
        const add = canManage ? (
          <Button variant="primary" icon={<Plus aria-hidden className="size-4" />} onClick={() => setAdding(true)}>
            Add people
          </Button>
        ) : null;
        return (
          <div className="flex flex-col gap-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <p className="text-body text-fg-muted">
                {people(c.people)} {c.people === 1 ? "holds" : "hold"} it
                {groups ? `, counting the members of ${groups} directory ${groups === 1 ? "group" : "groups"}` : ""}.
              </p>
              <div className="flex flex-wrap gap-2">
                {selected.length ? (
                  <Button variant="danger-ghost" onClick={() => setRemoving(selected)}>
                    Remove selected ({selected.length})
                  </Button>
                ) : null}
                {add}
              </div>
            </div>
            {rows.length > VIRTUAL_ABOVE ? (
              <VirtualTable label="People who hold it" columns={columns} rows={rows} rowKey={rowKey} />
            ) : (
              <DataTable
                label="People who hold it"
                columns={columns}
                rows={rows}
                rowKey={rowKey}
                rowName={personName}
                empty={
                  <EmptyState icon={<Users />} title="No one was given it">
                    Add people here, or give it through an invitation, a sign-up link or a directory group.
                  </EmptyState>
                }
              />
            )}
            <AddPeople
              c={c}
              held={new Set(direct.map((a) => a.user_id!))}
              open={adding}
              onClose={() => setAdding(false)}
              loading={assignMany.isPending}
              onAdd={(to, done, failed) =>
                assignMany.mutate(to, {
                  onSuccess: ({ assigned }) => {
                    toast.success(assigned ? `${people(assigned)} added` : "Everyone chosen had it already");
                    done();
                  },
                  onError: (e) => failed(errorText(e)),
                })
              }
            />
            <ConfirmDialog
              open={removing.length > 0}
              onClose={() => setRemoving([])}
              onConfirm={remove}
              loading={unassign.isPending}
              danger
              title={removing.length === 1 ? `Remove ${personName(removing[0]!)}?` : `Remove ${people(removing.length)}?`}
              description="They lose the roles this collection gave them that nothing else gives them."
              confirmLabel="Remove"
            />
          </div>
        );
      }}
    </QueryView>
  );
}

function GroupsTab({ c }: { c: RoleCollection }) {
  const { canManage } = useCurrentTenant();
  const toast = useToast();
  const { list, assign, unassign } = useAssignments(c);
  const [group, setGroup] = useState<string | null>(null);
  const [removing, setRemoving] = useState<RoleCollectionAssignment | null>(null);
  const [error, setError] = useState("");
  const open = () => {
    setError("");
    setGroup("");
  };
  const add = canManage ? (
    <Button variant="primary" icon={<Plus aria-hidden className="size-4" />} onClick={open}>
      Add group
    </Button>
  ) : undefined;
  return (
    <QueryView query={list} forbidden="see who holds a collection">
      {(all) => {
        const rows = all.filter((a) => a.subject === "group");
        return (
          <div className="flex flex-col gap-3">
            {rows.length && add ? <div className="flex justify-end">{add}</div> : null}
            <DataTable
              label="Directory groups"
              rows={rows}
              rowKey={(a) => a.id}
              rowName={(a) => a.group ?? ""}
              empty={
                <EmptyState icon={<Users />} title="No directory groups" action={add}>
                  Members of a group your identity provider syncs get these roles while they are in it.
                </EmptyState>
              }
              columns={[{ id: "group", header: "Group", priority: 1, cell: (a) => <span className="font-medium break-words text-fg">{a.group}</span> }]}
              actions={canManage ? (a) => [{ label: "Remove", danger: true, onSelect: () => setRemoving(a) }] : undefined}
            />
            <FormDialog
              open={group !== null}
              onClose={() => setGroup(null)}
              title="Add a directory group"
              submitLabel="Add"
              loading={assign.isPending}
              error={error || undefined}
              onSubmit={() => {
                setError("");
                if (!group?.trim()) return setError("Give the group's name.");
                assign.mutate(group.trim(), {
                  onSuccess: () => {
                    setGroup(null);
                    toast.success("Group added");
                  },
                  onError: (e) => setError(errorText(e)),
                });
              }}
            >
              <Field label="Group name" hint="Matches the SCIM group's display name, ignoring case.">
                {(id) => <Input id={id} autoFocus maxLength={256} value={group ?? ""} onChange={(e) => setGroup(e.target.value)} />}
              </Field>
            </FormDialog>
            <ConfirmDialog
              open={removing !== null}
              onClose={() => setRemoving(null)}
              onConfirm={() =>
                removing &&
                unassign.mutate([removing.id], {
                  onSuccess: () => toast.success("Group removed"),
                  onError: (e) => toast.error("Couldn't remove", errorText(e)),
                  onSettled: () => setRemoving(null),
                })
              }
              loading={unassign.isPending}
              danger
              title="Remove this group?"
              description={removing ? `People who hold these roles only because they are in the group ${removing.group} lose them.` : ""}
              confirmLabel="Remove group"
            />
          </div>
        );
      }}
    </QueryView>
  );
}

// --- Used by ---

function UsedByTab({ c }: { c: RoleCollection }) {
  const { ep } = useApp();
  const { canManage } = useCurrentTenant();
  const tid = c.tenant_id;
  const toast = useToast();
  // those that wait for an answer are bounded, unlike all that were ever sent
  const invitations = useQuery({
    queryKey: [...keys.invitations(tid), "pending", "all"],
    queryFn: () => everyPage<Invitation>(ep.client, `/v1/tenants/${encodeURIComponent(tid)}/invitations`, { state: "pending" }).then((r) => r.items),
  });
  const links = useQuery(queries.signupLinks(ep, tid));
  const patch = usePatch(c, (saved) => toast.success(saidSaved(saved)));
  const pending = (invitations.data ?? []).filter((i) => i.state === "pending" && i.collections?.includes(c.id));
  const live = (links.data?.items ?? []).filter((l) => l.state === "active" && l.collections?.includes(c.id));
  const checked = patch.isPending ? !!patch.variables?.on_join : c.on_join;
  return (
    <div className="flex flex-col gap-4">
      <Card className="p-4">
        <Switch
          label="Give to everyone who joins"
          description="People who join by any way get it: invitation, sign-up link, single sign-on or directory sync. Members who are already here are not changed."
          checked={checked}
          disabled={!canManage || patch.isPending}
          onChange={(on_join) => patch.mutate({ on_join })}
        />
      </Card>
      {invitations.isError || links.isError ? <InlineAlert tone="danger">{errorText(invitations.error ?? links.error)}</InlineAlert> : null}
      {invitations.isPending || links.isPending ? (
        <LoadingRows rows={2} />
      ) : pending.length || live.length ? (
        <Card>
          <ul aria-label="Used by" className="divide-y divide-border">
            {pending.map((i) => (
              <li key={i.id} className="flex items-center gap-3 px-4 py-2.5 text-body text-fg">
                <Mail aria-hidden className="size-4 shrink-0 text-fg-subtle" />
                <Link to="/t/$tid/invitations" params={{ tid }} className="min-w-0 break-all text-accent-text hover:underline">
                  Invitation to {i.email}
                </Link>
              </li>
            ))}
            {live.map((l) => (
              <li key={l.id} className="flex items-center gap-3 px-4 py-2.5 text-body text-fg">
                <Link2 aria-hidden className="size-4 shrink-0 text-fg-subtle" />
                <Link to="/t/$tid/invitations" params={{ tid }} className="min-w-0 break-words text-accent-text hover:underline">
                  Sign-up link “{l.label}”
                </Link>
              </li>
            ))}
          </ul>
        </Card>
      ) : invitations.isSuccess && links.isSuccess ? (
        <p className="text-body text-fg-muted">No pending invitation or working sign-up link names it.</p>
      ) : null}
    </div>
  );
}

// --- the page ---

function View({ c }: { c: RoleCollection }) {
  const { ep } = useApp();
  const { canManage } = useCurrentTenant();
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const tid = c.tenant_id;
  const [search, setSearch] = usePageSearch<{ tab?: string }>();
  const tab = TABS.find((t) => t.id === search.tab)?.id ?? "roles";
  // kept here, so that looking at another tab loses nothing
  const [draft, setDraft] = useState<RoleCollectionItem[] | null>(null);
  const [editing, setEditing] = useState<{ name: string; description: string } | null>(null);
  const [editError, setEditError] = useState("");
  const [deleting, setDeleting] = useState(false);
  const apps = useQuery(queries.apps(ep));
  const appName = (slug: string) => apps.data?.find((a) => a.slug === slug)?.name ?? slug;
  const rename = usePatch(
    c,
    () => {
      setEditing(null);
      toast.success("Collection saved");
    },
    setEditError,
  );
  const duplicate = useMutation({
    mutationFn: () => ep.createRoleCollection(tid, { name: `${c.name.slice(0, 93)} (copy)`, description: c.description, items: c.items.map(sendItem) }),
    onSuccess: (made) => {
      qc.setQueryData(collectionKeys.one(tid, made.id), made);
      void qc.invalidateQueries({ queryKey: collectionKeys.all(tid), exact: true });
      toast.success("Collection duplicated", "Nobody holds the copy yet.");
      void navigate({ to: "/t/$tid/collections/$id", params: { tid, id: made.id } });
    },
    onError: (e) => toast.error("Couldn't duplicate", errorText(e)),
  });
  const remove = useMutation({
    mutationFn: () => ep.deleteRoleCollection(tid, c.id),
    onSuccess: async () => {
      await navigate({ to: "/t/$tid/collections", params: { tid } });
      qc.removeQueries({ queryKey: collectionKeys.one(tid, c.id) });
      accessChanged(qc, tid);
      toast.success(`${c.name} deleted`);
    },
    onError: (e) => {
      setDeleting(false);
      toast.error("Couldn't delete the collection", errorText(e));
    },
  });
  const lost = c.items.map((i) => itemWords(i, appName)).join(", ");
  return (
    <>
      <PageHeader
        title={c.name}
        description={
          <span className="flex flex-wrap items-center gap-2">
            {c.description ? <span>{c.description}</span> : null}
            {c.on_join ? <Badge tone="accent">everyone who joins</Badge> : null}
            {c.state === "applying" ? <StatusBadge kind="binding" status="provisioning" label="applying" /> : null}
          </span>
        }
        actions={
          canManage ? (
            <>
              <IconButton
                label="Edit name and description"
                variant="secondary"
                onClick={() => {
                  setEditError("");
                  setEditing({ name: c.name, description: c.description });
                }}
              >
                <Pencil aria-hidden className="size-4" />
              </IconButton>
              <Menu
                align="end"
                trigger={({ open, toggle }) => (
                  <Button aria-label={`More actions for ${c.name}`} aria-haspopup="menu" aria-expanded={open} onClick={toggle} className="px-2" icon={<Ellipsis aria-hidden className="size-4" />} />
                )}
              >
                {(close) => (
                  <>
                    <MenuItem
                      disabled={duplicate.isPending}
                      onSelect={() => {
                        close();
                        duplicate.mutate();
                      }}
                    >
                      Duplicate
                    </MenuItem>
                    <MenuItem
                      danger
                      onSelect={() => {
                        close();
                        setDeleting(true);
                      }}
                    >
                      Delete
                    </MenuItem>
                  </>
                )}
              </Menu>
            </>
          ) : undefined
        }
      />
      <Tabs label="Collection" tabs={TABS} value={tab} onChange={(t) => setSearch({ tab: t === "roles" ? undefined : t })}>
        {tab === "roles" ? <RolesTab c={c} draft={draft} setDraft={setDraft} /> : tab === "people" ? <PeopleTab c={c} /> : tab === "groups" ? <GroupsTab c={c} /> : <UsedByTab c={c} />}
      </Tabs>
      <FormDialog
        open={editing !== null}
        onClose={() => setEditing(null)}
        title="Edit collection"
        submitLabel="Save"
        loading={rename.isPending}
        error={editError || undefined}
        fields={{ name: /name/i }}
        onSubmit={() => {
          setEditError("");
          if (!editing?.name.trim()) return setEditError("Give the collection a name.");
          rename.mutate({ name: editing.name.trim(), description: editing.description.trim() });
        }}
      >
        {(errors) => <NameFields name={editing?.name ?? ""} description={editing?.description ?? ""} onChange={setEditing} error={errors.name} />}
      </FormDialog>
      <ConfirmDialog
        open={deleting}
        onClose={() => setDeleting(false)}
        onConfirm={() => remove.mutate()}
        loading={remove.isPending}
        danger
        title={`Delete ${c.name}?`}
        description={
          c.people && lost
            ? `${people(c.people)} ${c.people === 1 ? "loses" : "lose"} the roles it gave that nothing else gives them: ${lost}.`
            : "Nobody loses a role."
        }
        confirmLabel="Delete"
      />
    </>
  );
}

function Content() {
  const { ep } = useApp();
  const { tid } = useCurrentTenant();
  const id = useParams({ strict: false, select: (p) => (p as { id?: string }).id ?? "" });
  const collection = useQuery({
    queryKey: collectionKeys.one(tid, id),
    queryFn: () => ep.roleCollection(tid, id),
    refetchInterval: (q) => (q.state.data?.state === "applying" ? APPLYING_MS : false),
  });
  if (!collection.data) {
    return (
      <>
        <PageHeader title="Role collection" />
        <QueryView query={collection} forbidden="see the organisation's role collections">
          {() => null}
        </QueryView>
      </>
    );
  }
  return <View key={collection.data.id} c={collection.data} />;
}

export function CollectionPage() {
  return (
    <AdminPage title="Role collection" what="see the organisation's role collections">
      <Content />
    </AdminPage>
  );
}
