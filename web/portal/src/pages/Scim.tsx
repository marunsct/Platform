// SPDX-License-Identifier: Apache-2.0
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { KeyRound, Plus, RefreshCw } from "lucide-react";
import { AdminPage } from "../app/AdminPage";
import { useAppName } from "../app/appName";
import { CodeValue } from "../app/CodeValue";
import { accessChanged, useCollections } from "../app/collections";
import { useCommand } from "../app/commands";
import { useApp } from "../app/context";
import { optimisticList } from "../app/optimistic";
import { keys, queries, useCurrentTenant } from "../app/queries";
import { Card, PageHeader, QueryView, errorText, formatDate } from "../app/states";
import type { GroupMapping, ScimTokenList, ScimTokenWithSecret } from "../lib/types";
import { Button, Combobox, ConfirmDialog, CopyField, DataTable, Dialog, EmptyState, Field, FormDialog, Input, Section, Select, useToast } from "../ui";

/** What a new mapping gives: a role in an app, or a role collection. */
interface NewMapping {
  group: string;
  to: "role" | "collection";
  app: string;
  role: string;
  collection: string;
}

export function ScimPage() {
  return (
    <AdminPage title="Directory sync" what="manage directory sync">
      <ScimContent />
    </AdminPage>
  );
}

function ScimContent() {
  const appName = useAppName();
  const { ep } = useApp();
  const { tid, canManage, isOwner } = useCurrentTenant();
  const qc = useQueryClient();
  const toast = useToast();
  const [tokenName, setTokenName] = useState<string | null>(null);
  const [created, setCreated] = useState<ScimTokenWithSecret | null>(null);
  const [revoking, setRevoking] = useState<string | null>(null);
  const [removing, setRemoving] = useState<GroupMapping | null>(null);
  const [mapping, setMapping] = useState<NewMapping | null>(null);
  const [error, setError] = useState("");
  const tokens = useQuery({ ...queries.scimTokens(ep, tid), enabled: isOwner });
  const mappings = useQuery(queries.groupMappings(ep, tid));
  const apps = useQuery(queries.tenantApps(ep, tid));
  const roles = useQuery({ queryKey: keys.roles(mapping?.app ?? ""), queryFn: () => ep.roles(mapping!.app), enabled: !!mapping?.app });

  // asked for when the form is open, or when a mapping names a collection
  const collections = useCollections(tid, canManage && (!!mapping || !!mappings.data?.some((m) => m.collection_id)));
  const collectionName = (m: GroupMapping) => m.collection ?? collections.data?.find((c) => c.id === m.collection_id)?.name ?? "a collection";

  const createToken = useMutation({
    mutationFn: (name: string) => ep.createScimToken(tid, name),
    onSuccess: (t) => {
      void qc.invalidateQueries({ queryKey: keys.scimTokens(tid) });
      setTokenName(null);
      setCreated(t);
    },
    onError: (e) => {
      void qc.invalidateQueries({ queryKey: keys.scimTokens(tid) }); // it may have been made though the reply was lost
      setError(errorText(e));
    },
  });
  const revoke = useMutation({
    mutationFn: (id: string) => ep.revokeScimToken(tid, id),
    // the row goes at once, and comes back if the server refuses
    onMutate: async (id) => {
      setRevoking(null);
      const key = keys.scimTokens(tid);
      await qc.cancelQueries({ queryKey: key, exact: true });
      const items = qc.getQueryData<ScimTokenList>(key)?.items ?? [];
      const at = items.findIndex((t) => t.id === id);
      const token = items[at];
      qc.setQueryData<ScimTokenList>(key, (now) => now && { ...now, items: now.items.filter((t) => t.id !== id) });
      return () =>
        qc.setQueryData<ScimTokenList>(key, (now) => (now && token && !now.items.some((t) => t.id === id) ? { ...now, items: [...now.items.slice(0, at), token, ...now.items.slice(at)] } : now));
    },
    onSuccess: () => toast.success("Token revoked"),
    onError: (e, _id, rollback) => {
      rollback?.();
      toast.error("Couldn't revoke", errorText(e));
    },
    onSettled: () => qc.invalidateQueries({ queryKey: keys.scimTokens(tid) }),
  });
  const addMapping = useMutation({
    mutationFn: () => {
      const { group, to, app, role, collection } = mapping!;
      return ep.createGroupMapping(tid, to === "collection" ? { group, collection_id: collection } : { group, app, role });
    },
    onSuccess: () => {
      setMapping(null);
      void qc.invalidateQueries({ queryKey: keys.groupMappings(tid) });
      accessChanged(qc, tid);
      toast.success("Mapping added");
    },
    onError: (e) => setError(errorText(e)),
  });
  const delMapping = useMutation({
    mutationFn: (id: string) => ep.deleteGroupMapping(tid, id),
    onMutate: (id) => {
      setRemoving(null);
      return optimisticList<GroupMapping>(qc, keys.groupMappings(tid), { remove: (m) => m.id === id });
    },
    onError: (e, _id, rollback) => {
      rollback?.();
      toast.error("Couldn't remove", errorText(e));
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: keys.groupMappings(tid) });
      accessChanged(qc, tid);
    },
  });
  const newToken = () => {
    setError("");
    setTokenName("");
  };
  const newMapping = () => {
    setError("");
    setMapping({ group: "", to: "role", app: "", role: "", collection: "" });
  };
  useCommand({ id: "scim.token.new", label: "New token", run: newToken, when: isOwner });
  useCommand({ id: "scim.mapping.new", label: "New mapping", run: newMapping, when: canManage });

  return (
    <>
      <PageHeader title="Directory sync" description="Connect Okta or Microsoft Entra with SCIM so people and groups are provisioned automatically." />
      <div className="flex flex-col gap-8">
        <Section
          title="SCIM tokens"
          action={
            isOwner && tokens.data ? (
              <Button icon={<Plus aria-hidden className="size-3.5" />} onClick={newToken}>
                New token
              </Button>
            ) : null
          }
        >
          {!isOwner ? (
            <EmptyState icon={<KeyRound />} title="Owners only">Only owners can manage SCIM tokens.</EmptyState>
          ) : (
            <QueryView query={tokens} forbidden="manage SCIM tokens">
              {(data) => (
                <div className="flex flex-col gap-3">
                  <Card className="flex flex-col gap-1 p-3">
                    <span className="text-small text-fg-muted">SCIM base URL</span>
                    <CodeValue value={data.scim_base_url} copyLabel="Copy base URL" />
                  </Card>
                  {data.items.length > 0 ? (
                    <DataTable
                      label="SCIM tokens"
                      rows={data.items}
                      rowKey={(t) => t.id}
                      rowName={(t) => t.name}
                      columns={[
                        { id: "name", header: "Name", priority: 1, cell: (t) => <span className="font-medium break-words text-fg">{t.name}</span> },
                        { id: "token", header: "Token", cell: (t) => <code className="font-mono text-small">{t.prefix}…</code> },
                        { id: "used", header: "Last used", cell: (t) => <span className="text-fg-muted">{formatDate(t.last_used_at)}</span> },
                      ]}
                      actions={(t) => [{ label: "Revoke", danger: true, onSelect: () => setRevoking(t.id) }]}
                    />
                  ) : null}
                </div>
              )}
            </QueryView>
          )}
        </Section>

        <Section
          title="Group to role mappings"
          description={
            <>
              Groups come from directory sync, or, without it, from sign-in (
              <Link to="/t/$tid/sso" params={{ tid }} className="text-accent-text underline">
                Single sign-on
              </Link>
              , Roles from groups).
            </>
          }
          action={
            canManage && mappings.data ? (
              <Button icon={<Plus aria-hidden className="size-3.5" />} onClick={newMapping}>
                New mapping
              </Button>
            ) : null
          }
        >
          <QueryView query={mappings} forbidden="manage group mappings">
            {(list) => (
              <DataTable
                label="Group to role mappings"
                rows={list}
                rowKey={(m) => m.id}
                rowName={(m) => (m.collection_id ? `${m.group}, collection ${collectionName(m)}` : `${m.group}, ${m.role} in ${appName(m.app ?? "")}`)}
                empty={<EmptyState icon={<RefreshCw />} title="No mappings" ask="empty">Map an identity-provider group to an app role so its members get access automatically.</EmptyState>}
                columns={[
                  { id: "group", header: "Group", priority: 1, cell: (m) => <span className="font-medium break-words text-fg">{m.group}</span> },
                  { id: "app", header: "App", cell: (m) => (m.collection_id ? "—" : appName(m.app ?? "")) },
                  { id: "role", header: "Role", cell: (m) => (m.collection_id ? `Collection: ${collectionName(m)}` : m.role) },
                ]}
                actions={canManage ? (m) => [{ label: "Remove", danger: true, onSelect: () => setRemoving(m) }] : undefined}
              />
            )}
          </QueryView>
        </Section>
      </div>

      <FormDialog
        open={tokenName !== null}
        onClose={() => setTokenName(null)}
        title="New SCIM token"
        description="Paste it into your identity provider. It is shown once."
        onSubmit={() => (tokenName?.trim() ? createToken.mutate(tokenName.trim()) : setError("Give the token a name."))}
        submitLabel="Create"
        loading={createToken.isPending}
        error={error}
        fields={{ name: /./ }}
      >
        {(errors) => (
          <Field label="Name" error={errors.name}>{(id) => <Input id={id} autoFocus value={tokenName ?? ""} onChange={(e) => setTokenName(e.target.value)} placeholder="e.g. Okta production" />}</Field>
        )}
      </FormDialog>
      <Dialog open={created !== null} onClose={() => setCreated(null)} once title="Copy your token" description="You won't be able to see it again." footer={<Button variant="primary" onClick={() => setCreated(null)}>Done</Button>}>
        {created ? <CopyField label="SCIM token" value={created.token} copyLabel="Copy token" /> : null}
      </Dialog>
      <FormDialog
        open={mapping !== null}
        onClose={() => setMapping(null)}
        title="Map a group to a role"
        onSubmit={() => {
          if (mapping?.to === "collection") return mapping.group.trim() && mapping.collection ? addMapping.mutate() : setError("Fill in group and collection.");
          return mapping && mapping.group.trim() && mapping.app && mapping.role ? addMapping.mutate() : setError("Fill in group, app and role.");
        }}
        submitLabel="Add"
        loading={addMapping.isPending}
        error={error}
      >
        <Field label="Group name" hint="Matches the SCIM group's display name, ignoring case.">
          {(id) => <Input id={id} autoFocus value={mapping?.group ?? ""} onChange={(e) => setMapping((m) => m && { ...m, group: e.target.value })} />}
        </Field>
        {collections.data?.length ? (
          <Field label="Give">
            {(id) => (
              <Select id={id} value={mapping?.to ?? "role"} onChange={(e) => setMapping((m) => m && { ...m, to: e.target.value as NewMapping["to"] })}>
                <option value="role">A role in an app</option>
                <option value="collection">A role collection</option>
              </Select>
            )}
          </Field>
        ) : null}
        {mapping?.to === "collection" ? (
          <Field label="Collection">
            {(id) => (
              <Combobox
                id={id}
                placeholder="Choose…"
                options={(collections.data ?? []).map((c) => ({ value: c.id, label: c.name }))}
                value={mapping.collection}
                onChange={(collection) => setMapping((m) => m && { ...m, collection })}
              />
            )}
          </Field>
        ) : (
          <>
            <Field label="App">
              {(id) => (
                <Combobox
                  id={id}
                  placeholder="Choose…"
                  options={(apps.data ?? []).map((a) => ({ value: a.app, label: appName(a.app) }))}
                  value={mapping?.app ?? ""}
                  onChange={(app) => setMapping((m) => m && { ...m, app, role: app === m.app ? m.role : "" })}
                />
              )}
            </Field>
            <Field label="Role">
              {(id) => (
                <Combobox
                  id={id}
                  placeholder="Choose…"
                  options={(roles.data ?? []).map((r) => ({ value: r.name, label: r.name }))}
                  value={mapping?.role ?? ""}
                  onChange={(role) => setMapping((m) => m && { ...m, role })}
                  disabled={!mapping?.app}
                />
              )}
            </Field>
          </>
        )}
      </FormDialog>
      <ConfirmDialog
        open={removing !== null}
        onClose={() => setRemoving(null)}
        onConfirm={() => removing && delMapping.mutate(removing.id)}
        danger
        title="Remove this mapping?"
        description={
          !removing
            ? ""
            : removing.collection_id
              ? `People who hold the roles of the collection ${collectionName(removing)} only because they are in the group ${removing.group} lose them. Roles granted by hand stay.`
              : `People who hold ${removing.role} in ${appName(removing.app ?? "")} only because they are in the group ${removing.group} lose it. Roles granted by hand stay.`
        }
        confirmLabel="Remove mapping"
      />
      <ConfirmDialog open={revoking !== null} onClose={() => setRevoking(null)} onConfirm={() => revoking && revoke.mutate(revoking)} danger title="Revoke this token?" description="The identity provider using it can no longer sync." confirmLabel="Revoke" />
    </>
  );
}
