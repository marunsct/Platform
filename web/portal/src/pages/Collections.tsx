// SPDX-License-Identifier: Apache-2.0
// The organisation's role collections, /t/<id>/collections (docs/review/2026-11-30-portals-roles-linking.md §2.6,
// screen R1).
import { useState } from "react";
import { Link, useNavigate } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Layers, Plus, Search } from "lucide-react";
import { AdminPage } from "../app/AdminPage";
import { collectionKeys, useCollections } from "../app/collections";
import { useCommand } from "../app/commands";
import { useApp } from "../app/context";
import { AppIcon } from "../app/Launcher";
import { queries, useCurrentTenant } from "../app/queries";
import { PageHeader, QueryView, errorText } from "../app/states";
import type { App, RoleCollection } from "../lib/types";
import { Badge, Button, DataTable, EmptyState, Field, FilterBar, FormDialog, Input, StatusBadge } from "../ui";
import { usePageSearch } from "./usePageSearch";

const MARKS = 4;

/** The apps a collection gives roles in: up to four marks, then how many more. */
function AppMarks({ collection, apps }: { collection: RoleCollection; apps: App[] }) {
  const slugs = [...new Set(collection.items.map((i) => i.app))];
  if (!slugs.length) return <span className="text-fg-subtle">—</span>;
  const named = slugs.map((s) => apps.find((a) => a.slug === s) ?? { id: s, slug: s, name: s, manifest: undefined });
  return (
    <span className="inline-flex items-center gap-1" title={named.map((a) => a.name).join(", ")}>
      {named.slice(0, MARKS).map((a) => (
        <AppIcon key={a.id} item={{ app: a.slug, name: a.name, icon: a.manifest?.launch?.icon }} size="sm" />
      ))}
      {named.length > MARKS ? <span className="text-small text-fg-muted">+{named.length - MARKS}</span> : null}
      <span className="sr-only">{named.map((a) => a.name).join(", ")}</span>
    </span>
  );
}

/** The name and description of a collection, as a dialog asks for them. */
export function NameFields({ name, description, onChange, error }: { name: string; description: string; onChange: (v: { name: string; description: string }) => void; error?: string }) {
  return (
    <>
      <Field label="Name" error={error}>
        {(id) => <Input id={id} autoFocus maxLength={100} placeholder="e.g. Analyst" value={name} onChange={(e) => onChange({ name: e.target.value, description })} />}
      </Field>
      <Field label="Description">{(id) => <Input id={id} maxLength={500} value={description} onChange={(e) => onChange({ name, description: e.target.value })} />}</Field>
    </>
  );
}

function NewDialog({ tid, open, onClose }: { tid: string; open: boolean; onClose: () => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [form, setForm] = useState({ name: "", description: "" });
  const [error, setError] = useState("");
  const make = useMutation({
    mutationFn: () => ep.createRoleCollection(tid, { name: form.name.trim(), description: form.description.trim() }),
    onSuccess: (c) => {
      qc.setQueryData(collectionKeys.one(tid, c.id), c);
      void qc.invalidateQueries({ queryKey: collectionKeys.all(tid), exact: true });
      setForm({ name: "", description: "" });
      onClose();
      void navigate({ to: "/t/$tid/collections/$id", params: { tid, id: c.id } });
    },
    onError: (e) => {
      void qc.invalidateQueries({ queryKey: collectionKeys.all(tid), exact: true }); // it may have been made though the reply was lost
      setError(errorText(e));
    },
  });
  return (
    <FormDialog
      open={open}
      onClose={onClose}
      title="New collection"
      description="Choose its roles and people next."
      submitLabel="Create"
      loading={make.isPending}
      error={error || undefined}
      fields={{ name: /name/i }}
      onSubmit={() => {
        setError("");
        if (!form.name.trim()) return setError("Give the collection a name.");
        make.mutate();
      }}
    >
      {(errors) => <NameFields {...form} onChange={setForm} error={errors.name} />}
    </FormDialog>
  );
}

function Content() {
  const { ep } = useApp();
  const { tid, canManage } = useCurrentTenant();
  const [search, setSearch] = usePageSearch<{ q?: string }>();
  const [making, setMaking] = useState(false);
  const collections = useCollections(tid);
  const apps = useQuery(queries.apps(ep));
  useCommand({ id: "collection.new", label: "New collection", run: () => setMaking(true), when: canManage });
  const newButton = canManage ? (
    <Button variant="primary" icon={<Plus aria-hidden className="size-4" />} onClick={() => setMaking(true)}>
      New collection
    </Button>
  ) : undefined;
  return (
    <>
      <PageHeader title="Role collections" description="Bundles of roles from one or more apps. Give a collection to people instead of giving roles one by one." actions={newButton} />
      <QueryView query={collections} forbidden="see the organisation's role collections">
        {(list) => {
          if (!list.length) {
            return (
              <EmptyState icon={<Layers />} title="No collections yet" ask="empty" action={newButton}>
                Make one for each kind of job, for example Analyst: viewer in Notes, reviewer in AgentCanvas.
              </EmptyState>
            );
          }
          const needle = (search.q ?? "").trim().toLowerCase();
          const shown = list.filter((c) => !needle || `${c.name} ${c.description}`.toLowerCase().includes(needle));
          return (
            <>
              <FilterBar fields={[{ type: "search", name: "q", label: "Search collections", placeholder: "Search by name or description" }]} values={{ q: search.q }} onChange={(v) => setSearch({ q: v.q })} />
              <DataTable
                label="Role collections"
                rows={shown}
                rowKey={(c) => c.id}
                rowName={(c) => c.name}
                empty={
                  <EmptyState icon={<Search />} title="No collection matches">
                    Try another name.
                  </EmptyState>
                }
                columns={[
                  {
                    id: "name",
                    header: "Name",
                    priority: 1,
                    cell: (c) => (
                      <div className="min-w-0 py-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <Link to="/t/$tid/collections/$id" params={{ tid, id: c.id }} className="font-medium break-words text-accent-text hover:underline">
                            {c.name}
                          </Link>
                          {c.on_join ? <Badge tone="accent">everyone who joins</Badge> : null}
                          {c.state === "applying" ? <StatusBadge kind="binding" status="provisioning" label="applying" /> : null}
                        </div>
                        {c.description ? <div className="text-small break-words text-fg-muted">{c.description}</div> : null}
                      </div>
                    ),
                  },
                  { id: "apps", header: "Apps", cell: (c) => <AppMarks collection={c} apps={apps.data ?? []} /> },
                  { id: "roles", header: "Roles", className: "tabular-nums", cell: (c) => c.items.length },
                  { id: "people", header: "People", className: "tabular-nums", cell: (c) => c.people },
                  { id: "groups", header: "Groups", className: "tabular-nums", cell: (c) => c.groups },
                ]}
              />
            </>
          );
        }}
      </QueryView>
      <NewDialog tid={tid} open={making} onClose={() => setMaking(false)} />
    </>
  );
}

export function CollectionsPage() {
  return (
    <AdminPage title="Role collections" what="see the organisation's role collections">
      <Content />
    </AdminPage>
  );
}
