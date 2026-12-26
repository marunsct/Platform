// SPDX-License-Identifier: Apache-2.0
import { lazy, Suspense, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AppWindow, ChevronRight, Plus, Search } from "lucide-react";
import { useApp } from "../app/context";
import { AdminPage } from "../app/AdminPage";
import { AppIcon, launchHref, useLauncher } from "../app/Launcher";
import { grantPages, idGroups, memberName, useMembersById, useMemberSearch } from "../app/people";
import { accessChanged, people } from "../app/collections";
import { optimisticList, optimisticPages } from "../app/optimistic";
import { keys, queries, useCurrentTenant } from "../app/queries";
import { Card, ErrorState, LoadingRows, PageHeader, QueryView, errorText } from "../app/states";
import { bindingKeys, bindingPlace, checkSentence, waitingWho, type Binding } from "../lib/bindings";
import { AppData } from "./AppData";
import type { App, DefaultRoleChoice, Grant, TenantApp, Workspace } from "../lib/types";
import { Avatar, Badge, Button, Combobox, ConfirmDialog, cx, DataTable, EmptyState, Field, FormDialog, InfiniteList, Input, Select, StatusBadge, useToast } from "../ui";
import { usePageSearch } from "./usePageSearch";

/** An enabled app with at most this many grants starts open. */
const OPEN_UP_TO = 5;
/** In the address: no app is open. */
const NONE = "-";
const PENDING = "pending-";

// the review after the change to access only through roles is a chunk of its own
const AccessReview = lazy(() => import("../app/AccessReview").then((m) => ({ default: m.AccessReview })));

const EnableDialog = lazy(() => import("./apps/EnableDialog").then((m) => ({ default: m.EnableDialog })));

interface NewGrant {
  user: string;
  role: string;
  workspace: string;
}

function GrantDialog({ app, tid, open, onClose, workspaces, onGrant }: { app: App; tid: string; open: boolean; onClose: () => void; workspaces: Workspace[]; onGrant: (g: NewGrant) => void }) {
  const { ep } = useApp();
  const roles = useQuery({ queryKey: keys.roles(app.slug), queryFn: () => ep.roles(app.slug), enabled: open });
  const found = useMemberSearch(tid, open);
  const [user, setUser] = useState("");
  const [name, setName] = useState("");
  // null until the person chooses: then the app's suggested role stands
  const [picked, setRole] = useState<string | null>(null);
  const role = picked ?? roles.data?.find((r) => r.name === app.manifest.default_role)?.name ?? "";
  const [workspace, setWorkspace] = useState("");
  const [error, setError] = useState("");
  return (
    <FormDialog
      open={open}
      onClose={onClose}
      title={`Grant a role in ${app.name}`}
      description="The member gets the role's permissions in their next token."
      submitLabel="Grant"
      onSubmit={() => {
        setError("");
        if (!user || !role) return setError("Choose a member and a role.");
        onGrant({ user, role, workspace });
        setUser("");
        setRole(null);
        setWorkspace("");
        onClose();
      }}
    >
      <Field label="Member">
        {(id) => (
          <Combobox
            id={id}
            aria-label="Member"
            autoFocus
            placeholder="Choose a member…"
            empty="No member matches."
            value={user}
            onChange={(id) => {
              setUser(id);
              setName(memberName(found.members.find((m) => m.user_id === id)!));
            }}
            {...found.search}
            chosen={{ value: user, label: name }}
            options={found.members.map((m) => ({
              value: m.user_id,
              label: memberName(m),
              description: m.display_name && m.email ? m.email : undefined,
              avatar: <Avatar name={memberName(m)} id={m.user_id} size="sm" />,
            }))}
          />
        )}
      </Field>
      <Field label="Role" error={error || undefined} hint={roles.data?.find((r) => r.name === role)?.description ?? undefined}>
        {(id) => (
          <Select id={id} value={role} onChange={(e) => setRole(e.target.value)} disabled={roles.isPending}>
            <option value="">{roles.isPending ? "Loading roles…" : "Choose a role…"}</option>
            {roles.data?.map((r) => (
              <option key={r.name} value={r.name}>
                {r.name}
              </option>
            ))}
          </Select>
        )}
      </Field>
      <Field label="Where" hint="A role for one workspace applies only there.">
        {(id) => (
          <Select id={id} value={workspace} onChange={(e) => setWorkspace(e.target.value)}>
            <option value="">Whole organisation</option>
            {workspaces
              .filter((w) => w.status === "active")
              .map((w) => (
                <option key={w.id} value={w.id}>
                  {w.name}
                </option>
              ))}
          </Select>
        )}
      </Field>
    </FormDialog>
  );
}

/** What Matura made for this organisation in each of the app's services (its database, cache, queue). */
function Bindings({ app, bindings }: { app: App; bindings: Binding[] }) {
  return (
    <section aria-label={`Services of ${app.name}`} className="border-t border-border">
      <DataTable
        label={`Services of ${app.name}`}
        className="rounded-none border-0 shadow-none"
        rows={bindings}
        rowKey={(b) => b.id}
        columns={[
          {
            id: "service",
            header: "Service",
            priority: 1,
            cell: (b) => (
              <span className="font-medium text-fg">
                {b.service} <span className="font-normal text-fg-muted">({b.kind})</span>
              </span>
            ),
          },
          {
            id: "state",
            header: "State",
            cell: (b) => (
              <div className="min-w-0 py-1">
                <StatusBadge kind="binding" status={b.state} label={b.state} />
                {b.waiting ? (
                  <div className="mt-1 max-w-xs text-small break-words text-fg-muted">
                    Waiting for {waitingWho(b)}: {b.waiting}
                  </div>
                ) : null}
                {b.data_check ? <div className="mt-1 max-w-xs text-small break-words text-fg-muted">Matura's count: {checkSentence(b.data_check)}</div> : null}
              </div>
            ),
          },
          {
            id: "mode",
            header: "Mode",
            className: "text-fg-muted",
            cell: (b) => (
              <>
                {b.mode}, managed by {b.manager === "app" ? "the app" : "the platform"}
              </>
            ),
          },
          { id: "where", header: "Where", className: "font-mono text-small break-all text-fg-muted", cell: (b) => bindingPlace(b) },
        ]}
      />
    </section>
  );
}

interface CardProps {
  app: App;
  ta?: TenantApp;
  workspaces: Workspace[];
  bindings: Binding[];
  open: boolean;
  onOpen: (open: boolean) => void;
}

function AppCard({ app, ta, workspaces, bindings, open, onOpen }: CardProps) {
  const { ep } = useApp();
  const { tid, canManage } = useCurrentTenant();
  const qc = useQueryClient();
  const toast = useToast();
  const [granting, setGranting] = useState(false);
  const [enabling, setEnabling] = useState(false);
  const [disabling, setDisabling] = useState(false);
  const [revoking, setRevoking] = useState<Grant | null>(null);
  const enabled = ta?.status === "enabled";
  const shown = enabled && open;
  // read only while they are shown, and the people they name with them
  const grants = useInfiniteQuery({ ...grantPages(ep, tid, { app: app.slug }), enabled: shown });
  const held = (grants.data?.pages ?? []).map((p) => p.items.filter((g) => g.app === app.slug && g.status === "active"));
  const holders = useMembersById(tid, held.flatMap((gs) => idGroups(gs.map((g) => g.subject_id))));
  const byId = holders.byId;
  // the members' list leaves out agents and service accounts, which hold roles too
  const agents = useQuery({ ...queries.agents(ep, tid), enabled: canManage && !holders.pending && held.flat().some((g) => !byId.has(g.subject_id)) });
  // counted here once all are read, so that a change shows at once
  const granted = grants.data && !grants.hasNextPage ? held.flat().length : (ta?.roles_granted ?? 0);
  const grantsChanged = () => {
    void qc.invalidateQueries({ queryKey: keys.grants(tid) });
    void qc.invalidateQueries({ queryKey: keys.tenantApps(tid) }); // how many there are
  };

  const toggled = () => {
    void qc.invalidateQueries({ queryKey: keys.tenantApps(tid) });
    // of an app never enabled before, the list held the name alone
    void qc.invalidateQueries({ queryKey: keys.apps });
    void qc.invalidateQueries({ queryKey: bindingKeys.tenant(tid) });
  };

  // the dialog stays until the server has answered: it may refuse the choice
  const enable = useMutation({
    mutationFn: (choice?: DefaultRoleChoice) => ep.enableApp(tid, app.slug, choice && { default_role: choice }),
    onSuccess: async (made) => {
      const known = qc.getQueryData<TenantApp[]>(keys.tenantApps(tid))?.some((a) => a.app === app.slug);
      await optimisticList<TenantApp>(qc, keys.tenantApps(tid), known ? { update: (a) => (a.app === app.slug ? { ...a, status: made.status } : a) } : { add: made });
      setEnabling(false);
      onOpen(true);
      const got = made.default_role;
      if (got) accessChanged(qc, tid);
      toast.success(
        `${app.name} enabled`,
        got && (got.applying ? `${got.role} is being given to ${people(got.people)}` : got.people ? `${got.role} given to ${people(got.people)}` : `Everyone who joins from now on gets ${got.role}`),
      );
    },
    onSettled: toggled,
  });

  const disable = useMutation({
    mutationFn: () => ep.disableApp(tid, app.slug),
    onMutate: () => {
      setDisabling(false);
      return optimisticList<TenantApp>(qc, keys.tenantApps(tid), { update: (a) => (a.app === app.slug ? { ...a, status: "disabled" } : a) });
    },
    onSuccess: () => toast.success(`${app.name} disabled`),
    onError: (e, _v, rollback) => {
      rollback?.();
      toast.error(`Couldn't disable ${app.name}`, errorText(e));
    },
    onSettled: toggled,
  });

  const grant = useMutation({
    mutationFn: (g: NewGrant) => ep.grant(tid, { app: app.slug, user_id: g.user, role: g.role, ...(g.workspace ? { workspace_id: g.workspace } : {}) }),
    // the row appears at once, marked as pending until the server has it
    onMutate: async (g) => {
      const row: Grant = {
        id: `${PENDING}${crypto.randomUUID()}`,
        tenant_id: tid,
        app_id: app.id,
        app: app.slug,
        workspace_id: g.workspace || null,
        subject_type: "user",
        subject_id: g.user,
        role: g.role,
        status: "active",
        version: 0,
      };
      onOpen(true);
      return { id: row.id, rollback: await optimisticPages<Grant>(qc, grantPages(ep, tid, { app: app.slug }).queryKey, { add: row }) };
    },
    onSuccess: (made, g, ctx) => {
      void optimisticPages<Grant>(qc, keys.grants(tid), { update: (x) => (x.id === ctx.id ? made : x) }).then(grantsChanged);
      toast.success("Role granted", `${g.role} in ${app.name}`);
    },
    onError: (e, _g, ctx) => {
      ctx?.rollback();
      grantsChanged();
      toast.error("Couldn't grant the role", errorText(e));
    },
  });

  const revoke = useMutation({
    mutationFn: (g: Grant) => ep.revokeGrant(tid, g.id),
    onMutate: (g) => {
      setRevoking(null);
      return optimisticPages<Grant>(qc, keys.grants(tid), { remove: (x) => x.id === g.id });
    },
    onError: (e, _g, rollback) => {
      rollback?.();
      toast.error("Couldn't revoke the role", errorText(e));
    },
    onSuccess: () => toast.success("Role revoked"),
    onSettled: grantsChanged,
  });

  // the launcher's address for this app, when the person may open it here
  const launcherItem = useLauncher(tid, enabled && !disable.isPending).data?.find((it) => it.app === app.slug);
  const launch = enabled && launcherItem ? launchHref(launcherItem) : undefined;
  const wsName = new Map(workspaces.map((w) => [w.id, w.name]));
  const who = (g: Grant) => {
    const m = byId.get(g.subject_id);
    return m ? memberName(m) : (agents.data?.find((a) => a.id === g.subject_id)?.name ?? g.subject_id.slice(0, 8));
  };
  const bodyId = `app-${app.slug}`;

  return (
    <section aria-label={app.name}>
      <Card className="overflow-hidden">
        <div className="flex flex-wrap items-center gap-3 p-4">
          {enabled ? (
            <button
              type="button"
              aria-expanded={shown}
              aria-controls={shown ? bodyId : undefined}
              aria-label={`Details of ${app.name}`}
              onClick={() => onOpen(!open)}
              className="-mx-1 flex size-(--control-h) shrink-0 items-center justify-center rounded-sm text-fg-muted hover:bg-bg-muted hover:text-fg"
            >
              <ChevronRight aria-hidden className={cx("size-4 transition-transform", shown && "rotate-90")} />
            </button>
          ) : null}
          <AppIcon item={{ app: app.slug, name: app.name, icon: app.manifest?.launch?.icon }} size="md" />
          <div className="min-w-0 flex-1 basis-40">
            <div className="flex flex-wrap items-center gap-2">
              <h2 className="text-heading break-words text-fg">{app.name}</h2>
              <StatusBadge kind="app" status={enabled ? "enabled" : "disabled"} />
              {enabled && ta?.placement ? (
                <Badge>
                  {ta.placement.mode} · {ta.placement.state}
                </Badge>
              ) : null}
              {enabled && canManage && ta?.everyone_role ? (
                <Link to="/t/$tid/collections/$id" params={{ tid, id: ta.everyone_role.collection_id }} title={`By the role collection ${ta.everyone_role.collection}`} className="rounded-sm hover:underline">
                  <Badge tone="accent">everyone who joins gets {ta.everyone_role.role}</Badge>
                </Link>
              ) : null}
            </div>
            <div className="font-mono text-small break-all text-fg-muted">
              {app.slug}
              {enabled && granted ? <span className="font-sans"> · {granted === 1 ? "1 role granted" : `${granted} roles granted`}</span> : null}
            </div>
          </div>
          {launch ? (
            <a href={launch} rel="noopener noreferrer" className="rounded-sm text-body font-medium text-accent-text hover:underline" aria-label={`Open ${app.name}`}>
              Open
            </a>
          ) : null}
          {canManage ? (
            <div className="flex flex-wrap gap-2">
              {enabled ? (
                <Button size="sm" icon={<Plus aria-hidden className="size-3.5" />} disabled={disable.isPending} onClick={() => setGranting(true)}>
                  Grant role
                </Button>
              ) : null}
              <Button size="sm" variant={enabled ? "danger-ghost" : "primary"} loading={disable.isPending} onClick={() => (enabled ? setDisabling(true) : (enable.reset(), setEnabling(true)))}>
                {enabled ? "Disable" : "Enable"}
              </Button>
            </div>
          ) : null}
        </div>
        {shown ? (
          <div id={bodyId}>
            <div className="border-t border-border">
              <InfiniteList
                query={grants}
                items={() => held.flat()}
                skeleton={<LoadingRows rows={2} />}
                renderError={(error, retry) => <ErrorState error={error} onRetry={retry} />}
                empty={
                  <p className="px-4 py-3 text-body text-fg-muted">
                    No one holds a role here yet.
                    {app.manifest.owner_role ? (
                      <>
                        {" "}
                        Owners act as <span className="font-medium">{app.manifest.owner_role}</span>.
                      </>
                    ) : null}
                  </p>
                }
              >
                {(rows) => (
                  <DataTable
                    label={`Roles in ${app.name}`}
                    className="rounded-none border-0 shadow-none"
                    rows={rows}
                    rowKey={(g) => g.id}
                    rowName={who}
                    columns={[
                      {
                        id: "member",
                        header: "Member",
                        priority: 1,
                        cell: (g) => (
                          <span className="flex flex-wrap items-center gap-1.5 font-medium text-fg">
                            {byId.has(g.subject_id) ? who(g) : <span className="font-mono text-small">{who(g)}</span>}
                            {g.id.startsWith(PENDING) ? <Badge>pending</Badge> : null}
                          </span>
                        ),
                      },
                      { id: "role", header: "Role", cell: (g) => <Badge tone="accent">{g.role}</Badge> },
                      { id: "where", header: "Where", className: "text-fg-muted", cell: (g) => (g.workspace_id ? (wsName.get(g.workspace_id) ?? "a workspace") : "Whole organisation") },
                    ]}
                    actions={canManage ? (g) => [{ label: "Revoke", danger: true, disabled: g.id.startsWith(PENDING), onSelect: () => setRevoking(g) }] : undefined}
                  />
                )}
              </InfiniteList>
            </div>
            {canManage && bindings.length ? <Bindings app={app} bindings={bindings} /> : null}
            {canManage && bindings.length ? <AppData app={app} tid={tid} /> : null}
          </div>
        ) : null}
      </Card>
      {canManage ? <GrantDialog app={app} tid={tid} open={granting} onClose={() => setGranting(false)} workspaces={workspaces} onGrant={(g) => grant.mutate(g)} /> : null}
      {enabling ? (
        <Suspense fallback={null}>
          <EnableDialog app={app} ta={ta} tid={tid} loading={enable.isPending} error={enable.error ? errorText(enable.error) : null} onClose={() => setEnabling(false)} onEnable={(choice) => enable.mutate(choice)} />
        </Suspense>
      ) : null}
      <ConfirmDialog
        open={disabling}
        onClose={() => setDisabling(false)}
        onConfirm={() => disable.mutate()}
        danger
        title={`Disable ${app.name}?`}
        description="Members can no longer sign in to it for this organisation. Its data and role grants stay, so enabling it again restores access."
        confirmLabel="Disable"
      />
      <ConfirmDialog
        open={revoking !== null}
        onClose={() => setRevoking(null)}
        onConfirm={() => revoking && revoke.mutate(revoking)}
        danger
        title="Revoke this role?"
        description={revoking ? `${byId.get(revoking.subject_id) ? who(revoking) : "The member"} loses ${revoking.role} in ${app.name} at their next token refresh.` : ""}
        confirmLabel="Revoke"
      />
    </section>
  );
}

export function AppsPage() {
  const [search] = usePageSearch<{ review?: string }>();
  if (search.review !== "defaults") return <AppList />;
  return (
    <AdminPage title="Review access" what="review access to apps">
      <Suspense fallback={<LoadingRows />}>
        <AccessReview />
      </Suspense>
    </AdminPage>
  );
}

/** A search field appears above the list when there are more apps than this. */
const SEARCH_FROM = 8;

function AppList() {
  const { ep } = useApp();
  const { tid, canManage } = useCurrentTenant();
  const [search, setSearch] = usePageSearch<{ open?: string }>();
  const [find, setFind] = useState("");
  const bindings = useQuery({ ...queries.bindings(ep, tid), enabled: canManage });
  const apps = useQuery(queries.apps(ep));
  const tenantApps = useQuery(queries.tenantApps(ep, tid));
  const workspaces = useQuery(queries.workspaces(ep, tid));
  return (
    <>
      <PageHeader title="App access" description="Turn apps on for this organisation and decide who holds which role in each." />
      <QueryView query={tenantApps} forbidden="manage apps">
        {(tas) => (
          <QueryView query={apps}>
            {(all) => {
              if (all.length === 0) {
                return (
                  <EmptyState icon={<AppWindow />} title="No apps registered">
                    The installation's operators register apps. Ask one of them if you expected one here.
                  </EmptyState>
                );
              }
              const enabled = new Set(tas.filter((t) => t.status === "enabled").map((t) => t.app));
              // the address says which are open; without it, the enabled apps with few grants
              const isOpen = (slug: string) =>
                search.open !== undefined
                  ? search.open.split(",").includes(slug)
                  : (tas.find((t) => t.app === slug)?.roles_granted ?? 0) <= OPEN_UP_TO;
              const setOpen = (slug: string, open: boolean) => {
                if (open === isOpen(slug) && (search.open !== undefined || enabled.has(slug))) return;
                const now = all.map((a) => a.slug).filter((s) => (s === slug ? open : enabled.has(s) && isOpen(s)));
                setSearch({ open: now.join(",") || NONE });
              };
              const needle = find.trim().toLowerCase();
              const found = all.filter((a) => !needle || a.name.toLowerCase().includes(needle) || a.slug.includes(needle));
              return (
                <div className="flex flex-col gap-3">
                  {all.length > SEARCH_FROM ? <Input type="search" aria-label="Search apps" placeholder="Search by name" value={find} onChange={(e) => setFind(e.target.value)} className="sm:max-w-xs" /> : null}
                  {found.length === 0 ? <EmptyState icon={<Search />} title="No app matches">Try another name.</EmptyState> : null}
                  {found
                    .sort((a, b) => Number(enabled.has(b.slug)) - Number(enabled.has(a.slug)) || a.name.localeCompare(b.name))
                    .map((a) => (
                      <AppCard
                        key={a.slug}
                        app={a}
                        ta={tas.find((t) => t.app === a.slug)}
                        workspaces={workspaces.data ?? []}
                        bindings={bindings.data?.filter((b) => b.app_id === a.id) ?? []}
                        open={isOpen(a.slug)}
                        onOpen={(open) => setOpen(a.slug, open)}
                      />
                    ))}
                </div>
              );
            }}
          </QueryView>
        )}
      </QueryView>
    </>
  );
}
