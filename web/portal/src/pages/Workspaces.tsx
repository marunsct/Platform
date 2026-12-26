// SPDX-License-Identifier: Apache-2.0
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { FolderKanban, Plus, Search } from "lucide-react";
import { useCommand } from "../app/commands";
import { useApp } from "../app/context";
import { optimisticList } from "../app/optimistic";
import { keys, queries, useCurrentTenant } from "../app/queries";
import { PageHeader, QueryView, errorText, formatDate } from "../app/states";
import type { Workspace } from "../lib/types";
import { Badge, Button, ConfirmDialog, DataTable, EmptyState, Field, FilterBar, FormDialog, Input, StatusBadge, useToast } from "../ui";
import { usePageSearch } from "./usePageSearch";

const PENDING = "pending-";

function NameDialog({ open, title, initial, taken, submitLabel, onClose, onSave }: { open: boolean; title: string; initial: string; /** The names of the others. */ taken: string[]; submitLabel: string; onClose: () => void; onSave: (name: string) => void }) {
  const [name, setName] = useState(initial);
  // each opening starts from what it is about
  const [was, setWas] = useState(open);
  if (open !== was) {
    setWas(open);
    if (open) setName(initial);
  }
  // two of the same name could not be told apart where a role is given in one of them
  const double = taken.some((n) => n.trim().toLowerCase() === name.trim().toLowerCase());
  return (
    <FormDialog open={open} onClose={onClose} title={title} submitLabel={submitLabel} disabled={!name.trim() || double} onSubmit={() => onSave(name.trim())}>
      <Field label="Name" error={double ? "Another workspace has this name." : undefined}>{(id) => <Input id={id} value={name} onChange={(e) => setName(e.target.value)} autoFocus maxLength={120} placeholder="e.g. Marketing" />}</Field>
    </FormDialog>
  );
}

export function WorkspacesPage() {
  const { ep } = useApp();
  const { tid, canManage } = useCurrentTenant();
  const qc = useQueryClient();
  const toast = useToast();
  const [search, setSearch] = usePageSearch<{ q?: string }>();
  const [creating, setCreating] = useState(false);
  const [renaming, setRenaming] = useState<Workspace | null>(null);
  const [archiving, setArchiving] = useState<Workspace | null>(null);
  const workspaces = useQuery(queries.workspaces(ep, tid));
  useCommand({ id: "workspace.new", label: "New workspace", run: () => setCreating(true), when: canManage });
  const settled = () => void qc.invalidateQueries({ queryKey: keys.workspaces(tid) });

  const create = useMutation({
    mutationFn: (name: string) => ep.createWorkspace(tid, name),
    // a row at once, marked as being made
    onMutate: async (name) => {
      setCreating(false);
      const row: Workspace = { id: `${PENDING}${crypto.randomUUID()}`, tenant_id: tid, name, status: "active", is_default: false, version: 0, updated_at: new Date().toISOString() };
      return { id: row.id, rollback: await optimisticList<Workspace>(qc, keys.workspaces(tid), { add: row }) };
    },
    onSuccess: (w, _name, ctx) => {
      qc.setQueryData<Workspace[]>(keys.workspaces(tid), (ws) => ws?.map((x) => (x.id === ctx.id ? w : x)));
      toast.success(`Workspace ${w.name} created`);
    },
    onError: (e, name, ctx) => {
      ctx?.rollback();
      toast.error(`Couldn't create the workspace ${name}`, errorText(e));
    },
    onSettled: settled,
  });
  const rename = useMutation({
    mutationFn: ({ w, name }: { w: Workspace; name: string }) => ep.renameWorkspace(tid, w.id, name),
    onMutate: ({ w, name }) => {
      setRenaming(null);
      return optimisticList<Workspace>(qc, keys.workspaces(tid), { update: (x) => (x.id === w.id ? { ...x, name } : x) });
    },
    onSuccess: (w) => {
      qc.setQueryData<Workspace[]>(keys.workspaces(tid), (ws) => ws?.map((x) => (x.id === w.id ? w : x)));
      toast.success("Workspace renamed");
    },
    onError: (e, { w }, rollback) => {
      rollback?.();
      toast.error(`Couldn't rename ${w.name}`, errorText(e));
    },
    onSettled: settled,
  });

  const setStatus = useMutation({
    mutationFn: ({ w, status }: { w: Workspace; status: "active" | "archived" }) => ep.setWorkspaceStatus(tid, w.id, status),
    onMutate: ({ w, status }) => {
      setArchiving(null);
      return optimisticList<Workspace>(qc, keys.workspaces(tid), { update: (x) => (x.id === w.id ? { ...x, status } : x) });
    },
    onSuccess: (w) => {
      qc.setQueryData<Workspace[]>(keys.workspaces(tid), (ws) => ws?.map((x) => (x.id === w.id ? w : x)));
      toast.success(`${w.name} ${w.status === "archived" ? "archived" : "restored"}`);
    },
    onError: (e, { w, status }, rollback) => {
      rollback?.();
      toast.error(`Couldn't ${status === "archived" ? "archive" : "restore"} ${w.name}`, errorText(e));
    },
    onSettled: settled,
  });

  const newButton = (
    <Button variant="primary" icon={<Plus aria-hidden className="size-4" />} onClick={() => setCreating(true)}>
      New workspace
    </Button>
  );

  return (
    <>
      <PageHeader title="Workspaces" description="Workspaces divide an organisation's data in apps that support them. App roles can be granted per workspace." actions={canManage ? newButton : undefined} />
      <QueryView query={workspaces} forbidden="see workspaces">
        {(list) => {
          if (list.length === 0) {
            return (
              <EmptyState icon={<FolderKanban />} title="No workspaces yet" ask="empty" action={canManage ? <Button onClick={() => setCreating(true)}>New workspace</Button> : undefined}>
                A workspace keeps one team's or project's data apart in the apps that support it, and a role can be granted in one workspace only.
              </EmptyState>
            );
          }
          const needle = (search.q ?? "").trim().toLowerCase();
          return (
            <>
              <FilterBar fields={[{ type: "search", name: "q", label: "Search workspaces", placeholder: "Search by name" }]} values={{ q: search.q }} onChange={(v) => setSearch({ q: v.q })} />
              <DataTable
                label="Workspaces"
                rows={list.filter((w) => !needle || w.name.toLowerCase().includes(needle))}
                rowKey={(w) => w.id}
                rowName={(w) => w.name}
                empty={
                  <EmptyState icon={<Search />} title="No workspaces match">
                    Try another name.
                  </EmptyState>
                }
                columns={[
                  {
                    id: "name",
                    header: "Name",
                    priority: 1,
                    cell: (w) => (
                      <span className="flex flex-wrap items-center gap-1.5">
                        <span className="font-medium wrap-anywhere text-fg">{w.name}</span>
                        {w.is_default ? <Badge>default</Badge> : null}
                        {w.id.startsWith(PENDING) ? <Badge>saving</Badge> : null}
                      </span>
                    ),
                  },
                  { id: "status", header: "Status", cell: (w) => <StatusBadge kind="user" status={w.status} /> },
                  { id: "updated", header: "Updated", className: "text-fg-muted", cell: (w) => formatDate(w.updated_at) },
                ]}
                actions={
                  canManage
                    ? (w) => [
                        { label: "Rename", disabled: w.id.startsWith(PENDING), onSelect: () => setRenaming(w) },
                        // the default one takes whatever names no workspace, and stays
                        ...(w.is_default
                          ? []
                          : w.status === "archived"
                            ? [{ label: "Restore", onSelect: () => setStatus.mutate({ w, status: "active" }) }]
                            : [{ label: "Archive", disabled: w.id.startsWith(PENDING), onSelect: () => setArchiving(w) }]),
                      ]
                    : undefined
                }
              />
            </>
          );
        }}
      </QueryView>
      <NameDialog open={creating} title="New workspace" initial="" taken={workspaces.data?.map((w) => w.name) ?? []} submitLabel="Create" onClose={() => setCreating(false)} onSave={(n) => create.mutate(n)} />
      <NameDialog
        open={renaming !== null}
        title="Rename workspace"
        initial={renaming?.name ?? ""}
        taken={workspaces.data?.filter((w) => w.id !== renaming?.id).map((w) => w.name) ?? []}
        submitLabel="Save"
        onClose={() => setRenaming(null)}
        onSave={(n) => renaming && rename.mutate({ w: renaming, name: n })}
      />
      <ConfirmDialog
        open={archiving !== null}
        onClose={() => setArchiving(null)}
        onConfirm={() => archiving && setStatus.mutate({ w: archiving, status: "archived" })}
        title={`Archive ${archiving?.name ?? ""}?`}
        description="Nobody can work in it or be given a role in it until you restore it. Nothing is deleted."
        confirmLabel="Archive"
      />
    </>
  );
}
