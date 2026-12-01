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
import { Badge, Button, DataTable, EmptyState, Field, FilterBar, FormDialog, Input, StatusBadge, useToast } from "../ui";
import { usePageSearch } from "./usePageSearch";

const PENDING = "pending-";

function NameDialog({ open, title, initial, submitLabel, onClose, onSave }: { open: boolean; title: string; initial: string; submitLabel: string; onClose: () => void; onSave: (name: string) => void }) {
  const [name, setName] = useState(initial);
  // each opening starts from what it is about
  const [was, setWas] = useState(open);
  if (open !== was) {
    setWas(open);
    if (open) setName(initial);
  }
  return (
    <FormDialog open={open} onClose={onClose} title={title} submitLabel={submitLabel} disabled={!name.trim()} onSubmit={() => onSave(name.trim())}>
      <Field label="Name">{(id) => <Input id={id} value={name} onChange={(e) => setName(e.target.value)} autoFocus maxLength={200} placeholder="e.g. Marketing" />}</Field>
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
                        <span className="font-medium break-words text-fg">{w.name}</span>
                        {w.is_default ? <Badge>default</Badge> : null}
                        {w.id.startsWith(PENDING) ? <Badge>saving</Badge> : null}
                      </span>
                    ),
                  },
                  { id: "status", header: "Status", cell: (w) => <StatusBadge kind="user" status={w.status} /> },
                  { id: "updated", header: "Updated", className: "text-fg-muted", cell: (w) => formatDate(w.updated_at) },
                ]}
                actions={canManage ? (w) => [{ label: "Rename", disabled: w.id.startsWith(PENDING), onSelect: () => setRenaming(w) }] : undefined}
              />
            </>
          );
        }}
      </QueryView>
      <NameDialog open={creating} title="New workspace" initial="" submitLabel="Create" onClose={() => setCreating(false)} onSave={(n) => create.mutate(n)} />
      <NameDialog
        open={renaming !== null}
        title="Rename workspace"
        initial={renaming?.name ?? ""}
        submitLabel="Save"
        onClose={() => setRenaming(null)}
        onSave={(n) => renaming && rename.mutate({ w: renaming, name: n })}
      />
    </>
  );
}
