// SPDX-License-Identifier: Apache-2.0
import { lazy, Suspense, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Bot, KeyRound, Plus, Search } from "lucide-react";
import { AdminPage } from "../app/AdminPage";
import { useAppName } from "../app/appName";
import { accessChanged, useEnabledApps } from "../app/collections";
import { useCommand } from "../app/commands";
import { useApp } from "../app/context";
import { optimisticList } from "../app/optimistic";
import { keys, queries, useCurrentTenant } from "../app/queries";
import { PageHeader, QueryView, errorText, formatDate, relative } from "../app/states";
import type { Agent, AgentWithSecret } from "../lib/types";
import { Badge, Button, ConfirmDialog, CopyField, DataTable, Dialog, EmptyState, Field, FilterBar, FormDialog, Input, Select, StatusBadge, useToast } from "../ui";
import { chosenGrants, RolesPart, TokenPart, type RoleChoice } from "./agents/Extras";
import { usePageSearch } from "./usePageSearch";

const ChangeRoles = lazy(() => import("./agents/ChangeRoles").then((m) => ({ default: m.ChangeRoles })));

const AgentKeys = lazy(() => import("./agents/ApiKeys").then((m) => ({ default: m.AgentKeys })));

const Clients = lazy(() => import("./account/Clients").then((m) => ({ default: m.Clients })));
const Activity = lazy(() => import("./agents/Activity").then((m) => ({ default: m.Activity })));

/** The credentials, shown once: closing the dialog forgets them. */
function SecretDialog({ tid, agent, onClose }: { tid: string; agent: AgentWithSecret | null; onClose: () => void }) {
  return (
    <Dialog
      open={agent !== null}
      onClose={onClose}
      once
      size="lg"
      title={`Credentials for ${agent?.name ?? ""}`}
      description="Copy the secret now. It is shown once and cannot be retrieved later; rotate it if lost."
      footer={
        <Button variant="primary" onClick={onClose}>
          Done
        </Button>
      }
    >
      {agent ? (
        <>
          <CopyField label="Client ID" value={agent.client_id} copyLabel="Copy ID" />
          <CopyField label="Client secret" value={agent.client_secret} hint={agent.token_endpoint ? `Token endpoint: ${agent.token_endpoint}` : undefined} copyLabel="Copy secret" />
          <TokenPart tid={tid} agent={agent} />
        </>
      ) : null}
    </Dialog>
  );
}

function CreateDialog({ open, onClose, onCreated }: { open: boolean; onClose: () => void; onCreated: (a: AgentWithSecret) => void }) {
  const { ep } = useApp();
  const { tid } = useCurrentTenant();
  const qc = useQueryClient();
  const [kind, setKind] = useState<"service" | "agent">("agent");
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [roles, setRoles] = useState<RoleChoice>({});
  const [error, setError] = useState("");
  const apps = useEnabledApps(tid, open);
  const create = useMutation({
    // the answer holds the secret: it goes to the dialog that shows it, and is not kept as the mutation's result
    mutationFn: async () => {
      const grants = chosenGrants(apps.list, roles);
      const made = await ep.createAgent(tid, { kind, name: name.trim(), ...(description.trim() ? { description: description.trim() } : {}), ...(grants.length ? { grants } : {}) });
      onClose();
      onCreated(made);
      if (grants.length) accessChanged(qc, tid);
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.agents(tid) });
      setName("");
      setDescription("");
      setRoles({});
    },
    onError: (e) => {
      void qc.invalidateQueries({ queryKey: keys.agents(tid) }); // it may have been made though the reply was lost
      setError(errorText(e));
    },
  });
  return (
    <FormDialog
      open={open}
      onClose={onClose}
      title="New service account or agent"
      description="It becomes a member of this organisation. Give it the roles it needs now, or later with Change roles."
      submitLabel="Create"
      loading={create.isPending}
      error={error || undefined}
      fields={{ name: /\bname\b/i }}
      onSubmit={() => {
        setError("");
        if (!name.trim()) return setError("Give it a name.");
        create.mutate();
      }}
    >
      {(errors) => (
        <>
          <Field label="Type">
            {(id) => (
              <Select id={id} value={kind} onChange={(e) => setKind(e.target.value as "service" | "agent")}>
                <option value="agent">AI agent</option>
                <option value="service">Service account</option>
              </Select>
            )}
          </Field>
          <Field label="Name" error={errors.name}>
            {(id) => <Input id={id} value={name} onChange={(e) => setName(e.target.value)} autoFocus />}
          </Field>
          <Field label="Description">{(id) => <Input id={id} value={description} onChange={(e) => setDescription(e.target.value)} />}</Field>
          <RolesPart tid={tid} apps={apps.list} pending={apps.pending} error={apps.error} value={roles} onChange={setRoles} />
        </>
      )}
    </FormDialog>
  );
}

export function AgentsPage() {
  return (
    <AdminPage title="Agents" what="manage agents">
      <AgentsContent />
    </AdminPage>
  );
}

function AgentsContent() {
  const appName = useAppName();
  const { ep } = useApp();
  const { tid, canManage } = useCurrentTenant();
  const qc = useQueryClient();
  const toast = useToast();
  const [search, setSearch] = usePageSearch<{ q?: string; agent?: string }>();
  const [creating, setCreating] = useState(false);
  const [secret, setSecret] = useState<AgentWithSecret | null>(null);
  const [deleting, setDeleting] = useState<Agent | null>(null);
  const [rotating, setRotating] = useState<Agent | null>(null);
  const [stopping, setStopping] = useState<Agent | null>(null);
  const [changing, setChanging] = useState<string | null>(null);
  const agents = useQuery(queries.agents(ep, tid));
  const [keysOf, setKeysOf] = useState<string | null>(null);
  const keyed = agents.data?.find((a) => a.id === keysOf);
  const roled = agents.data?.find((a) => a.id === changing);
  useCommand({ id: "agent.new", label: "New agent", run: () => setCreating(true), when: canManage });
  const refresh = () => qc.invalidateQueries({ queryKey: keys.agents(tid) });
  const toggle = useMutation({
    mutationFn: (a: Agent) => ep.setAgentStatus(tid, a.id, a.status === "active" ? "deactivated" : "active", a.version),
    onMutate: (a) =>
      optimisticList<Agent>(qc, keys.agents(tid), { update: (x) => (x.id === a.id ? { ...x, status: a.status === "active" ? "deactivated" : "active" } : x) }),
    onSuccess: (a) => {
      // the new version, for the next change; the reply may leave the grants out
      qc.setQueryData<Agent[]>(keys.agents(tid), (as) => as?.map((x) => (x.id === a.id ? { ...x, ...a, grants: a.grants ?? x.grants } : x)));
      toast.success(a.status === "active" ? `${a.name} reactivated` : `${a.name} deactivated`, a.status === "active" ? undefined : "Its tokens are refused straight away.");
    },
    onError: (e, _a, rollback) => {
      rollback?.();
      toast.error("Couldn't change status", errorText(e));
    },
    onSettled: refresh,
  });
  const rotate = useMutation({
    // as in CreateDialog: the secret is in the dialog's state alone
    mutationFn: async (a: Agent) => {
      const made = await ep.rotateAgentSecret(tid, a.id);
      setRotating(null);
      setSecret(made);
    },
    onSuccess: () => void refresh(),
    onError: (e) => {
      setRotating(null);
      void refresh();
      toast.error("Couldn't rotate", errorText(e));
    },
  });
  const remove = useMutation({
    mutationFn: (a: Agent) => ep.deleteAgent(tid, a.id),
    onSuccess: (_r, a) => {
      setDeleting(null);
      void refresh();
      toast.success(`${a.name} deleted`);
    },
    // the dialog says why, unless it was left meanwhile
    onError: (e, a) => void (deleting?.id !== a.id && toast.error("Couldn't delete", errorText(e))),
  });

  return (
    <>
      <PageHeader
        title="Agents"
        description="Service accounts and AI agents that call apps on their own or on behalf of people."
        actions={
          canManage ? (
            <Button variant="primary" icon={<Plus aria-hidden className="size-4" />} onClick={() => setCreating(true)}>
              New agent
            </Button>
          ) : undefined
        }
      />
      <QueryView query={agents} forbidden="manage agents">
        {(list) => {
          if (list.length === 0) {
            return (
              <EmptyState icon={<Bot />} title="No agents yet" ask="empty" action={canManage ? <Button onClick={() => setCreating(true)}>New agent</Button> : undefined}>
                Create one to give a script or an AI agent its own identity and audit trail.
              </EmptyState>
            );
          }
          const needle = (search.q ?? "").trim().toLowerCase();
          return (
            <>
              <FilterBar fields={[{ type: "search", name: "q", label: "Search agents", placeholder: "Search by name or client ID" }]} values={{ q: search.q }} onChange={(v) => setSearch({ q: v.q })} />
              <DataTable
                label="Agents"
                rows={list.filter((a) => !needle || `${a.name} ${a.client_id}`.toLowerCase().includes(needle))}
                rowKey={(a) => a.id}
                rowName={(a) => a.name}
                empty={
                  <EmptyState icon={<Search />} title="No agents match">
                    Try another name.
                  </EmptyState>
                }
                columns={[
                  {
                    id: "name",
                    header: "Name",
                    priority: 1,
                    cell: (a) => (
                      <div className="min-w-0 py-1">
                        <div className="flex flex-wrap items-center gap-1.5 font-medium break-words text-fg">
                          <button type="button" title="What it did" onClick={() => setSearch({ agent: a.id })} className="min-w-0 rounded-sm text-left break-words hover:underline">
                            {a.name}
                          </button>
                          <Badge>{a.kind === "agent" ? "agent" : "service"}</Badge>
                        </div>
                        <div className="font-mono text-small break-all text-fg-muted">{a.client_id}</div>
                      </div>
                    ),
                  },
                  {
                    id: "roles",
                    header: "Roles",
                    cell: (a) => {
                      const held = (a.grants ?? []).filter((g) => g.status === "active");
                      return held.length ? (
                        <div className="flex flex-wrap gap-1 max-sm:justify-end">
                          {held.map((g) => (
                            <Badge key={g.id}>
                              {appName(g.app)}: {g.role}
                            </Badge>
                          ))}
                        </div>
                      ) : (
                        <span className="text-small text-fg-subtle">—</span>
                      );
                    },
                  },
                  { id: "status", header: "Status", cell: (a) => <StatusBadge kind="user" status={a.status} /> },
                  { id: "token", header: "Last token", className: "text-fg-muted", cell: (a) => (a.last_token_at ? relative(a.last_token_at) : "—") },
                  { id: "expires", header: "Expires", className: "text-fg-muted", cell: (a) => formatDate(a.expires_at) },
                  { id: "rotated", header: "Secret rotated", className: "text-fg-muted", cell: (a) => formatDate(a.secret_rotated_at) },
                ]}
                inlineActions={4}
                actions={(a) => {
                  const activity = { label: "Activity", onSelect: () => setSearch({ agent: a.id }) };
                  if (!canManage) return [activity];
                  const toggling = toggle.isPending && toggle.variables?.id === a.id;
                  return [
                    activity,
                    { label: "Change roles", onSelect: () => setChanging(a.id) },
                    ...(a.kind === "service" ? [{ label: "API keys", onSelect: () => setKeysOf(a.id) }] : []),
                    { label: "Rotate", icon: <KeyRound aria-hidden className="size-3.5" />, loading: rotate.isPending && rotate.variables?.id === a.id, onSelect: () => setRotating(a) },
                    { label: a.status === "active" ? "Deactivate" : "Reactivate", disabled: toggling, onSelect: () => (a.status === "active" ? setStopping(a) : toggle.mutate(a)) },
                    {
                      label: "Delete",
                      danger: true,
                      onSelect: () => {
                        remove.reset();
                        setDeleting(a);
                      },
                    },
                  ];
                }}
              />
            </>
          );
        }}
      </QueryView>
      {canManage ? (
        <Suspense fallback={null}>
          <div className="mt-8">
            <Clients tid={tid} />
          </div>
        </Suspense>
      ) : null}
      <CreateDialog open={creating} onClose={() => setCreating(false)} onCreated={setSecret} />
      {agents.data && search.agent ? (
        <Suspense fallback={null}>
          <Activity key={search.agent} tid={tid} id={search.agent} agent={agents.data.find((a) => a.id === search.agent)} canManage={canManage} onClose={() => setSearch({ agent: undefined })} />
        </Suspense>
      ) : null}
      {roled ? (
        <Suspense fallback={null}>
          <ChangeRoles key={roled.id} tid={tid} agent={roled} onClose={() => setChanging(null)} />
        </Suspense>
      ) : null}
      {keyed ? (
        <Suspense fallback={null}>
          <AgentKeys key={keyed.id} tid={tid} agent={keyed} onClose={() => setKeysOf(null)} />
        </Suspense>
      ) : null}
      <SecretDialog tid={tid} agent={secret} onClose={() => setSecret(null)} />
      <ConfirmDialog
        open={stopping !== null}
        onClose={() => setStopping(null)}
        onConfirm={() => {
          if (stopping) toggle.mutate(stopping);
          setStopping(null);
        }}
        title={`Deactivate ${stopping?.name ?? ""}?`}
        description="Its tokens and keys are refused straight away, so whatever runs with them stops. You can reactivate it."
        confirmLabel="Deactivate"
      />
      <ConfirmDialog
        open={rotating !== null}
        onClose={() => setRotating(null)}
        onConfirm={() => rotating && rotate.mutate(rotating)}
        loading={rotate.isPending}
        danger
        title={`Rotate the secret of ${rotating?.name ?? ""}?`}
        description="The current secret stops working at once. Anything that uses it fails until you give it the new one, which is shown only once."
        confirmLabel="Rotate secret"
      />
      <ConfirmDialog
        open={deleting !== null}
        onClose={() => setDeleting(null)}
        onConfirm={() => deleting && remove.mutate(deleting)}
        loading={remove.isPending}
        danger
        title={`Delete ${deleting?.name ?? ""}?`}
        description="Its credentials stop working and its app roles are revoked. Audit history is kept."
        confirmLabel="Delete"
        error={remove.error && errorText(remove.error)}
      />
    </>
  );
}
