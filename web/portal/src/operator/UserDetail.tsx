// SPDX-License-Identifier: Apache-2.0
// One account as an operator sees it: the profile, which organisations it belongs to, and the three things only an
// operator can do to it everywhere. What it is in an organisation is that organisation's business.
import { useState } from "react";
import { Link, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowLeft, Building2, Trash2 } from "lucide-react";
import { useMe } from "../app/queries";
import { PageHeader, QueryView, errorText, formatDateTime } from "../app/states";
import { ApiError } from "../lib/api";
import { sentence } from "../lib/errors";
import { Button, Card, ConfirmDialog, DataTable, DescriptionList, EmptyState, Field, FormDialog, InlineAlert, Input, Seal, Section, StatusBadge, useToast } from "../ui";
import { operatorKeys, tenantsChanged, userChanged, useOperatorApi, type UserDetail } from "./api";
import { UserBadges, userName } from "./user";

type Action = "deactivate" | "reactivate" | "revoke" | "delete";

const done: Record<Action, string> = {
  deactivate: "Account deactivated",
  reactivate: "Account reactivated",
  revoke: "Tokens revoked",
  delete: "User deleted",
};

function Content({ user: u }: { user: UserDetail }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const me = useMe();
  const [asking, setAsking] = useState<Action | null>(null);
  const [typed, setTyped] = useState("");
  const name = userName(u);
  const failed: Record<Exclude<Action, "delete">, string> = {
    deactivate: `Couldn't deactivate ${name}`,
    reactivate: `Couldn't reactivate ${name}`,
    revoke: `Couldn't revoke ${name}'s tokens`,
  };
  const act = useMutation({
    mutationFn: async (a: Action) => {
      if (a === "revoke") await api.revokeUserTokens(u.id);
      else if (a === "delete") await api.deleteUser(u.id);
      else await api.setUserStatus(u.id, a === "deactivate" ? "deactivated" : "active");
    },
    onSuccess: (_r, a) => {
      setAsking(null);
      toast.success(done[a]);
    },
    onError: (e, a) => {
      if (a === "delete") return; // shown in its dialog
      setAsking(null);
      toast.error(failed[a], errorText(e));
    },
    // an erased account also leaves the organisations it was in
    onSettled: (_r, _e, a) => Promise.all([userChanged(qc, u.id), a === "delete" ? tenantsChanged(qc) : null]),
  });
  const open = (a: Action) => {
    setTyped("");
    act.reset();
    setAsking(a);
  };
  const gone = u.status === "deleted";
  const self = u.id === me.data?.user.id;
  const person = u.kind === "human";
  const confirm = u.email || u.id;
  const ready = typed.trim().toLowerCase() === confirm.toLowerCase();
  // the only owner of an organisation cannot be erased: the server names those organisations
  const soleOwner = act.error instanceof ApiError && act.error.code === "last-owner";
  return (
    <>
      <PageHeader
        title={name}
        secondary={!gone && person && !self ? [{ label: "Delete", danger: true, icon: <Trash2 aria-hidden className="size-3.5" />, onSelect: () => open("delete") }] : undefined}
        actions={
          gone ? undefined : (
            <>
              <Button onClick={() => open("revoke")}>Revoke tokens</Button>
              {person && !self ? (
                u.status === "active" ? (
                  <Button onClick={() => open("deactivate")}>Deactivate</Button>
                ) : (
                  <Button variant="primary" loading={act.isPending} onClick={() => act.mutate("reactivate")}>
                    Reactivate
                  </Button>
                )
              ) : null}
            </>
          )
        }
      />
      {self ? <p className="mb-3 text-body text-fg-muted">This is your own account: another operator has to deactivate or delete it.</p> : null}
      {u.kind !== "human" ? <p className="mb-3 text-body text-fg-muted">Its organisation deactivates or deletes it, on its Agents page.</p> : null}
      <div className="flex flex-col gap-8">
        <Card>
          <DescriptionList
            items={[
              {
                label: "Status",
                value: (
                  <span className="flex flex-wrap justify-end gap-1">
                    <UserBadges user={u} />
                  </span>
                ),
              },
              { label: "Email", value: u.email ? `${u.email}${u.email_verified ? "" : " (not verified)"}` : "none", copy: !gone && u.email ? u.email : undefined },
              { label: "Last changed", value: formatDateTime(u.updated_at) },
              { label: "User id", value: <span className="select-all">{u.id}</span>, mono: true, copy: gone ? undefined : u.id },
            ]}
          />
        </Card>
        <Section title="Organisations" label="Organisations">
          <DataTable
            label="Organisations"
            rows={u.tenants}
            rowKey={(t) => t.id}
            empty={<EmptyState icon={<Building2 />} title="A member of none" />}
            columns={[
              {
                id: "tenant",
                header: "Organisation",
                priority: 1,
                cell: (t) => (
                  <span className="flex items-center gap-2.5 py-1">
                    <Seal name={t.name} id={t.id} />
                    <span className="min-w-0">
                      <Link to="/operator/tenants/$tenantId" params={{ tenantId: t.id }} className="font-medium text-accent-text hover:underline">
                        {t.name}
                      </Link>
                      <span className="block font-mono text-caption font-normal text-fg-muted">{t.slug}</span>
                    </span>
                  </span>
                ),
              },
              { id: "status", header: "Status", cell: (t) => <StatusBadge kind="tenant" status={t.status} /> },
            ]}
          />
        </Section>
      </div>
      <ConfirmDialog
        open={asking === "revoke"}
        onClose={() => setAsking(null)}
        onConfirm={() => act.mutate("revoke")}
        loading={act.isPending}
        danger
        title={`Revoke ${name}'s tokens?`}
        description="Every access token issued to them until now stops working, in every organisation. Their sign-in sessions stay, so they can get new tokens; deactivate the account to stop that."
        confirmLabel="Revoke them"
      />
      <ConfirmDialog
        open={asking === "deactivate"}
        onClose={() => setAsking(null)}
        onConfirm={() => act.mutate("deactivate")}
        loading={act.isPending}
        danger
        title={`Deactivate ${name}?`}
        description="In every organisation: their tokens stop working at once and they get no new ones until you reactivate the account. Memberships and roles stay."
        confirmLabel="Deactivate them"
      />
      <FormDialog
        open={asking === "delete"}
        onClose={() => setAsking(null)}
        title={`Delete ${name}?`}
        description="This cannot be undone. Their memberships and app roles end in every organisation, apps are told to delete or anonymise them, and their name and email are erased."
        submitLabel="Delete user"
        danger
        loading={act.isPending}
        disabled={!ready}
        onSubmit={() => act.mutate("delete")}
      >
        <Field label={u.email ? "Type their email address to confirm" : "Type the user id to confirm"} hint={<span className="font-mono">{confirm}</span>}>
          {(id) => <Input id={id} autoFocus autoComplete="off" value={typed} onChange={(e) => setTyped(e.target.value)} />}
        </Field>
        {act.error && asking === "delete" ? (
          <InlineAlert tone="danger" role="alert">
            {act.error instanceof ApiError ? sentence(act.error.detail) : errorText(act.error)}
            {soleOwner ? (
              <ul className="mt-1 list-disc pl-4">
                {(act.error as ApiError).tenants?.map((id) => (
                  <li key={id}>{u.tenants.find((t) => t.id === id)?.name ?? id}</li>
                ))}
              </ul>
            ) : null}
          </InlineAlert>
        ) : null}
      </FormDialog>
    </>
  );
}

export function UserDetailPage() {
  const api = useOperatorApi();
  const uid = useParams({ strict: false, select: (p: { userId?: string }) => p.userId ?? "" });
  const user = useQuery({ queryKey: operatorKeys.user(uid), queryFn: () => api.user(uid) });
  return (
    <>
      <Link to="/operator/users" className="mb-3 inline-flex items-center gap-1 text-body text-fg-muted hover:text-fg">
        <ArrowLeft className="size-3.5" aria-hidden /> Users
      </Link>
      {user.isPending ? <PageHeader title="" loading /> : null}
      <QueryView query={user}>{(u) => <Content key={u.id} user={u} />}</QueryView>
    </>
  );
}
