// SPDX-License-Identifier: Apache-2.0
// A member's access in the panel that manages them (docs/review/2026-11-30-portals-roles-linking.md §2.6, screen R3):
// the role collections they hold, and per app each role in effect with where it comes from.
import { useState, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { accessChanged, AddOne, Chip, collectionKeys, useCollections, useEnabledApps } from "./collections";
import { useApp } from "./context";
import { queries } from "./queries";
import { errorText } from "./states";
import type { GrantSource, Member, MemberAccess } from "../lib/types";
import { Badge, Button, ConfirmDialog, Field, FormDialog, InlineAlert, Select, Spinner, useToast } from "../ui";

export function sourceLabel(s: GrantSource): string {
  if (s.kind === "collection") return `collection (${s.collection ?? "unnamed"})${s.group ? ` through group ${s.group}` : ""}`;
  if (s.kind === "directory") return s.group ? `directory (${s.group})` : "directory";
  return s.kind === "owner" ? "owner" : "by hand";
}

type HeldRole = MemberAccess["apps"][number]["roles"][number];
type Taking = { kind: "collection"; id: string; name: string; through: boolean } | { kind: "role"; grant: string; role: string; app: string };

/** Only a grant that nothing but a hand made can be revoked by hand. */
const byHand = (r: HeldRole) => !!r.grant_id && r.sources.every((s) => s.kind === "direct");

function GiveRole({ tid, member, name, open, onClose }: { tid: string; member: Member; name: string; open: boolean; onClose: () => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const apps = useEnabledApps(tid, open).list;
  const workspaces = useQuery({ ...queries.workspaces(ep, tid), enabled: open });
  const [slug, setSlug] = useState("");
  // null until the person chooses: then the app's suggested role stands
  const [picked, setPicked] = useState<string | null>(null);
  const [workspace, setWorkspace] = useState("");
  const [error, setError] = useState("");
  const app = apps.find((a) => a.slug === slug);
  const role = picked ?? app?.roles.find((r) => r.name === app.manifest?.default_role)?.name ?? "";
  const close = () => {
    setSlug("");
    setPicked(null);
    setWorkspace("");
    setError("");
    onClose();
  };
  const give = useMutation({
    mutationFn: () => ep.grant(tid, { app: slug, user_id: member.user_id, role, ...(workspace ? { workspace_id: workspace } : {}) }),
    onSuccess: () => {
      toast.success("Role granted", `${role} in ${app?.name ?? slug}`);
      close();
    },
    onError: (e) => setError(errorText(e)),
    onSettled: () => accessChanged(qc, tid),
  });
  return (
    <FormDialog
      open={open}
      onClose={close}
      title={`Give ${name} a role`}
      description="The member gets the role's permissions in their next token."
      submitLabel="Grant"
      loading={give.isPending}
      error={error || undefined}
      onSubmit={() => {
        setError("");
        if (!slug || !role) return setError("Choose an app and a role.");
        give.mutate();
      }}
    >
      <Field label="App">
        {(id) => (
          <Select
            id={id}
            value={slug}
            onChange={(e) => {
              setSlug(e.target.value);
              setPicked(null);
            }}
          >
            <option value="">Choose an app…</option>
            {apps.map((a) => (
              <option key={a.slug} value={a.slug}>
                {a.name}
              </option>
            ))}
          </Select>
        )}
      </Field>
      <Field label="Role" hint={app?.roles.find((r) => r.name === role)?.description ?? undefined}>
        {(id) => (
          <Select id={id} value={role} onChange={(e) => setPicked(e.target.value)} disabled={!app}>
            <option value="">Choose a role…</option>
            {app?.roles.map((r) => (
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
            {(workspaces.data ?? [])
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

/**
 * The section for the member's panel, and the dialogs it opens: those go beside the panel, not inside it, so that
 * closing one leaves the panel open.
 */
export function useMemberAccess(tid: string, member: Member, name: string, enabled: boolean): { section: ReactNode; dialogs: ReactNode } {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [giving, setGiving] = useState(false);
  const [taking, setTaking] = useState<Taking | null>(null);
  const access = useQuery({ queryKey: collectionKeys.memberAccess(tid, member.user_id), queryFn: () => ep.memberAccess(tid, member.user_id), enabled });
  const collections = useCollections(tid, enabled);
  const workspaces = useQuery({ ...queries.workspaces(ep, tid), enabled: !!access.data?.apps.some((a) => a.roles.some((r) => r.workspace_id)) });
  const assign = useMutation({
    mutationFn: (id: string) => ep.assignRoleCollection(tid, id, { user_id: member.user_id }),
    onSuccess: (_a, id) => toast.success(`${name} was given ${collections.data?.find((c) => c.id === id)?.name ?? "the collection"}`),
    onError: (e) => toast.error("Couldn't add the collection", errorText(e)),
    onSettled: () => accessChanged(qc, tid),
  });
  const take = useMutation({
    mutationFn: (t: Taking) => {
      if (t.kind === "role") return ep.revokeGrant(tid, t.grant);
      const held = access.data!.collections.find((c) => c.id === t.id)!;
      return ep.unassignRoleCollection(tid, t.id, held.assignment_id!);
    },
    onSuccess: (_r, t) => toast.success(t.kind === "role" ? "Role revoked" : `${t.name} was removed`),
    onError: (e, t) => toast.error(t.kind === "role" ? "Couldn't revoke the role" : "Couldn't remove the collection", errorText(e)),
    onSettled: () => {
      setTaking(null);
      accessChanged(qc, tid);
    },
  });

  const body = (a: MemberAccess) => {
    const apps = a.apps.filter((x) => x.roles.length);
    const held = new Set(a.collections.filter((c) => c.assignment_id).map((c) => c.id));
    const offered = (collections.data ?? []).filter((c) => !held.has(c.id)).map((c) => ({ value: c.id, label: c.name, description: c.description || undefined }));
    return (
      <>
        <div role="group" aria-label="Collections" className="flex flex-col gap-2">
          <h4 className="text-small font-medium text-fg-muted">Collections</h4>
          {a.collections.length ? (
            <ul className="flex flex-wrap gap-1.5">
              {a.collections.map((c) => (
                <li key={c.id}>
                  <Chip
                    label={c.name}
                    removeLabel={`Remove collection ${c.name}`}
                    onRemove={c.assignment_id ? () => setTaking({ kind: "collection", id: c.id, name: c.name, through: !!c.groups?.length }) : undefined}
                    why={c.assignment_id ? undefined : `Held through the directory group ${c.groups?.join(", ") ?? ""}: change it there.`}
                  />
                </li>
              ))}
            </ul>
          ) : (
            <p className="text-small text-fg-muted">None.</p>
          )}
          {offered.length ? <AddOne label="Add a collection" options={offered} loading={assign.isPending} onAdd={(id) => assign.mutate(id)} /> : null}
        </div>
        {apps.length === 0 ? (
          <InlineAlert tone="warning">No access to any app</InlineAlert>
        ) : (
          apps.map((x) => (
            <div key={x.app} role="group" aria-label={x.name} className="rounded-md border border-border px-3 py-2">
              <h4 className="text-small font-medium text-fg">{x.name}</h4>
              <ul className="flex flex-col gap-1.5 pt-1.5">
                {x.roles.map((r) => (
                  <li key={`${r.role} ${r.workspace_id ?? ""}`} className="flex flex-wrap items-center gap-1.5 text-small">
                    <span className="font-medium break-words text-fg">{r.role}</span>
                    {r.workspace_id ? <span className="text-fg-muted">in {workspaces.data?.find((w) => w.id === r.workspace_id)?.name ?? "a workspace"}</span> : null}
                    {r.sources.map((s, i) => (
                      <Badge key={i}>{sourceLabel(s)}</Badge>
                    ))}
                    {byHand(r) ? (
                      <Button size="sm" variant="danger-ghost" className="ml-auto" aria-label={`Remove ${r.role} in ${x.name}`} onClick={() => setTaking({ kind: "role", grant: r.grant_id!, role: r.role, app: x.name })}>
                        Remove
                      </Button>
                    ) : null}
                  </li>
                ))}
              </ul>
            </div>
          ))
        )}
        <div>
          <Button size="sm" onClick={() => setGiving(true)}>
            Give a role
          </Button>
        </div>
      </>
    );
  };

  const section = enabled ? (
    <section aria-label="Access to apps" className="flex flex-col gap-3">
      <h3 className="text-small font-semibold text-fg">Access to apps</h3>
      {access.isPending ? <Spinner className="size-4" /> : access.isError ? <p className="text-small text-fg-muted">{errorText(access.error)}</p> : body(access.data)}
    </section>
  ) : null;
  const dialogs = (
    <>
      <GiveRole tid={tid} member={member} name={name} open={giving} onClose={() => setGiving(false)} />
      <ConfirmDialog
        open={taking !== null}
        onClose={() => setTaking(null)}
        onConfirm={() => taking && take.mutate(taking)}
        loading={take.isPending}
        danger
        title={!taking ? "" : taking.kind === "role" ? "Revoke this role?" : `Remove ${taking.name} from ${name}?`}
        description={
          !taking
            ? ""
            : taking.kind === "role"
              ? `${name} loses ${taking.role} in ${taking.app} at their next token refresh.`
              : `They lose the roles it gave them that nothing else gives them.${taking.through ? " They still hold it through a directory group." : ""}`
        }
        confirmLabel={taking?.kind === "role" ? "Revoke" : "Remove"}
      />
    </>
  );
  return { section, dialogs };
}
