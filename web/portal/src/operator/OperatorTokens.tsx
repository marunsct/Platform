// SPDX-License-Identifier: Apache-2.0
// Operator tokens: what scripts and CI jobs sign in with, each for the routes its scopes name (docs/guide/kubernetes.md
// "Scripts and CI"). A chunk of its own.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { KeyRound, Plus } from "lucide-react";
import { useCommand } from "../app/commands";
import { useApp } from "../app/context";
import { queries } from "../app/queries";
import { PageHeader, QueryView, errorText, formatDate, formatDateTime } from "../app/states";
import { Badge, Button, Checkbox, ConfirmDialog, DataTable, EmptyState, Field, FormDialog, Input, OnceDialog, Select, useToast, type Column, type Once } from "../ui";
import { auditChanged, operatorKeys, useOperatorApi, type OperatorToken } from "./api";

/** The server's scopes (OperatorScope in api/openapi.yaml) and what each reaches. */
const SCOPES: [string, string][] = [
  ["apps:write", "Register and change apps, their roles, secrets and webhooks (matura app apply)."],
  ["readiness:read", "Read the readiness report, its evidence and the counts (matura check)."],
  ["evidence:write", "Record evidence, such as a backup's restore test."],
  ["tenants:read", "Read the organisations' records, plans, limits and security policies."],
  ["tenants:write", "Rename, suspend, resume, delete and restore organisations; change plans and security policies."],
  ["service-instances:write", "Register and assign database and cache servers, and confirm that an app's data is gone."],
  ["data:read", "Read apps' data maps and data runs."],
  ["data:write", "Ask for a plan, a count or an isolation check."],
  ["data-logins:write", "Register, test and remove the login Matura counts an app's rows with."],
  ["keys:rewrap", "See the encryption keys' state and rewrap them."],
  ["audit:read", "Read, verify and export the installation's audit log."],
];

const LONGEST = "90";
const LIFETIMES = [
  ["1", "1 day"],
  ["7", "7 days"],
  ["30", "30 days"],
  [LONGEST, "90 days, the most"],
];
const DAY_MS = 86_400_000;

const works = (t: OperatorToken) => !t.revoked_at && Date.parse(t.expires_at) > Date.now();

function NewToken({ onClose, onMade }: { onClose: () => void; onMade: (o: Once) => void }) {
  const { ep } = useApp();
  const api = useOperatorApi();
  const qc = useQueryClient();
  const apps = useQuery(queries.apps(ep));
  const [name, setName] = useState("");
  const [scopes, setScopes] = useState<string[]>([]);
  const [app, setApp] = useState("");
  const [days, setDays] = useState("30");
  const create = useMutation({
    // the reply holds the token: it goes to the dialog and is not kept with the mutation
    mutationFn: async () => {
      const made = await api.createOperatorToken({
        name: name.trim(),
        scopes: [...scopes, ...(app ? [`app-conformance:${app}`] : [])],
        // the longest is the server's own default, whatever this computer's clock says
        ...(days === LONGEST ? {} : { expires_at: new Date(Date.now() + Number(days) * DAY_MS).toISOString() }),
      });
      onMade({
        title: `New operator token ${made.name}`,
        label: "Token",
        value: made.secret ?? "",
        hint: `It works until ${formatDateTime(made.expires_at)}. Keep it in your script's or CI's secret store, as MATURA_TOKEN.`,
      });
    },
    onSuccess: onClose,
    // it may have been made though the reply was lost
    onSettled: () => Promise.all([qc.invalidateQueries({ queryKey: operatorKeys.tokens }), auditChanged(qc)]),
  });
  return (
    <FormDialog
      open
      onClose={onClose}
      title="New operator token"
      description="Give each script or CI job a token of its own, with only the scopes it needs."
      size="lg"
      submitLabel="Create token"
      loading={create.isPending}
      disabled={!name.trim() || (!scopes.length && !app)}
      onSubmit={() => create.mutate()}
      error={create.error ? errorText(create.error) : undefined}
    >
      <Field label="Name" hint="Where it is used. The audit log and this list name it.">
        {(id) => <Input id={id} autoFocus autoComplete="off" maxLength={100} placeholder="e.g. release pipeline" value={name} onChange={(e) => setName(e.target.value)} />}
      </Field>
      <fieldset>
        <legend className="mb-2 text-small font-medium text-fg">Scopes</legend>
        <div className="grid gap-3 sm:grid-cols-2">
          {SCOPES.map(([scope, what]) => (
            <Checkbox
              key={scope}
              label={scope}
              description={what}
              checked={scopes.includes(scope)}
              onChange={(e) => setScopes(e.target.checked ? [...scopes, scope] : scopes.filter((s) => s !== scope))}
            />
          ))}
        </div>
      </fieldset>
      <Field label="Conformance runs of an app" hint="Lets the conformance kit record its runs of this app, and of no other.">
        {(id) => (
          <Select id={id} value={app} onChange={(e) => setApp(e.target.value)}>
            <option value="">none</option>
            {apps.data?.map((a) => (
              <option key={a.slug} value={a.slug}>
                {a.name}
              </option>
            ))}
          </Select>
        )}
      </Field>
      <Field label="Works for">
        {(id) => (
          <Select id={id} value={days} onChange={(e) => setDays(e.target.value)}>
            {LIFETIMES.map(([value, label]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
          </Select>
        )}
      </Field>
    </FormDialog>
  );
}

export function OperatorTokensPage() {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [making, setMaking] = useState(false);
  const [once, setOnce] = useState<Once | null>(null);
  const [revoking, setRevoking] = useState<OperatorToken | null>(null);
  const [all, setAll] = useState(false);
  const tokens = useQuery({ queryKey: operatorKeys.tokens, queryFn: api.operatorTokens });
  useCommand({ id: "operator-token.new", label: "New operator token", run: () => setMaking(true) });
  const revoke = useMutation({
    mutationFn: (t: OperatorToken) => api.revokeOperatorToken(t.id),
    onSuccess: (_r, t) => {
      setRevoking(null);
      toast.success(`${t.name} revoked`);
    },
    // the dialog says why, unless it was left meanwhile
    onError: (e, t) => void (revoking?.id !== t.id && toast.error("Couldn't revoke the token", errorText(e))),
    onSettled: () => Promise.all([qc.invalidateQueries({ queryKey: operatorKeys.tokens }), auditChanged(qc)]),
  });
  const add = (
    <Button variant="primary" icon={<Plus aria-hidden className="size-4" />} onClick={() => setMaking(true)}>
      New token
    </Button>
  );
  const columns: Column<OperatorToken>[] = [
    { id: "name", header: "Name", priority: 1, cell: (t) => <span className="font-medium break-words text-fg">{t.name}</span> },
    {
      id: "scopes",
      header: "Scopes",
      cell: (t) => (
        <div className="flex flex-wrap gap-1 py-1 max-sm:justify-end">
          {t.scopes.map((s) => (
            <Badge key={s}>{s}</Badge>
          ))}
        </div>
      ),
    },
    { id: "created", header: "Created", className: "text-fg-muted sm:whitespace-nowrap", cell: (t) => formatDate(t.created_at) },
    { id: "expires", header: "Expires", className: "text-fg-muted sm:whitespace-nowrap", cell: (t) => formatDate(t.expires_at) },
    { id: "used", header: "Last used", className: "text-fg-muted sm:whitespace-nowrap", cell: (t) => (t.last_used_at ? formatDateTime(t.last_used_at) : "never") },
    {
      id: "actions",
      header: <span className="sr-only">Actions</span>,
      align: "right",
      cell: (t) =>
        works(t) ? (
          <Button
            size="sm"
            variant="danger-ghost"
            aria-label={`Revoke ${t.name}`}
            onClick={() => {
              revoke.reset();
              setRevoking(t);
            }}
          >
            Revoke
          </Button>
        ) : (
          <Badge>{t.revoked_at ? "revoked" : "expired"}</Badge>
        ),
    },
  ];
  return (
    <>
      <PageHeader title="Operator tokens" description="What scripts and CI jobs sign in with. A token reaches only what its scopes name, and works for 90 days at most." actions={add} />
      <QueryView query={tokens}>
        {(list) => {
          const live = list.filter(works);
          const past = list.length - live.length;
          return (
            <div className="flex flex-col gap-3">
              <DataTable
                label="Operator tokens"
                rows={all ? list : live}
                rowKey={(t) => t.id}
                empty={
                  <EmptyState icon={<KeyRound />} title="No operator tokens" action={<Button onClick={() => setMaking(true)}>New token</Button>}>
                    Make one for a script that applies apps, checks readiness or reports a backup.
                  </EmptyState>
                }
                columns={columns}
              />
              {past ? (
                <div>
                  <Button size="sm" variant="ghost" onClick={() => setAll(!all)}>
                    {all ? "Hide those that no longer work" : `Show ${past} that no longer work`}
                  </Button>
                </div>
              ) : null}
            </div>
          );
        }}
      </QueryView>
      {making ? <NewToken onClose={() => setMaking(false)} onMade={setOnce} /> : null}
      <OnceDialog secret={once} onClose={() => setOnce(null)} />
      <ConfirmDialog
        open={revoking !== null}
        onClose={() => setRevoking(null)}
        onConfirm={() => revoking && revoke.mutate(revoking)}
        loading={revoke.isPending}
        danger
        title={`Revoke ${revoking?.name ?? "this token"}?`}
        description="It stops working at once. A script that still uses it is refused until you give it another."
        confirmLabel="Revoke"
        error={revoke.error && errorText(revoke.error)}
      />
    </>
  );
}
