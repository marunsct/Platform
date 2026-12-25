// SPDX-License-Identifier: Apache-2.0
// API keys for scripts (docs/guide/api-keys.md): the person's own, on My account, and the parts a service account's
// keys share with them (pages/agents/ApiKeys.tsx). Loaded when shown.
import { useState } from "react";
import { queryOptions, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { KeyRound, Plus } from "lucide-react";
import { useApp } from "../../app/context";
import { useTenants } from "../../app/queries";
import { StepUpButton } from "../../app/SecondFactor";
import { QueryView, errorText, formatDate } from "../../app/states";
import { ApiError, type ApiClient } from "../../lib/api";
import type { MyTenant } from "../../lib/types";
import { Badge, Button, Checkbox, ConfirmDialog, DataTable, EmptyState, Field, FormDialog, InlineAlert, Input, OnceDialog, Section, Select, useToast, type Column, type Once } from "../../ui";

export interface ApiKey {
  id: string;
  tenant_id: string;
  tenant_name: string;
  holder_id: string;
  app: string;
  app_name: string;
  name: string;
  prefix: string;
  permissions: string[];
  created_at: string;
  expires_at: string;
  last_used_at: string | null;
}
interface Options {
  allowed: boolean;
  max_days: number;
  apps: { app: string; name: string; permissions: { name: string; description?: string }[] }[];
}
interface NewKey {
  app: string;
  name: string;
  permissions: string[];
  expires_in_days: number;
}
/** A service account whose keys an owner or admin manages; without one the keys are the person's own. */
export interface Holder {
  tid: string;
  id: string;
  name: string;
}

const enc = encodeURIComponent;
const tenant = (tid: string) => `/v1/tenants/${enc(tid)}`;
const calls = (api: ApiClient, of?: Holder) => ({
  list: () => api.get<{ items: ApiKey[] }>(of ? `${tenant(of.tid)}/api-keys?holder=${enc(of.id)}` : "/v1/me/api-keys").then((r) => r.items),
  options: (tid: string) => api.get<Options>(`${tenant(tid)}/api-key-options${of ? `?holder=${enc(of.id)}` : ""}`),
  create: (tid: string, body: NewKey) => (of ? api.post<ApiKey & { key: string }>(`${tenant(tid)}/agents/${enc(of.id)}/api-keys`, body) : api.post<ApiKey & { key: string }>("/v1/me/api-keys", { tenant_id: tid, ...body })),
  revoke: (id: string) => api.del(of ? `${tenant(of.tid)}/api-keys/${enc(id)}` : `/v1/me/api-keys/${enc(id)}`),
});

const listKey = (of?: Holder) => (of ? ["tenant", of.tid, "api-keys", of.id] : ["me", "api-keys"]);
export const keysQuery = (api: ApiClient, of?: Holder) => queryOptions({ queryKey: listKey(of), queryFn: calls(api, of).list });

const over = (k: ApiKey) => Date.parse(k.expires_at) <= Date.now();

/** The keys, with a way to revoke each. */
export function KeyTable({ rows, holder }: { rows: ApiKey[]; holder?: Holder }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [asked, setAsked] = useState<ApiKey | null>(null);
  const revoke = useMutation({
    mutationFn: (k: ApiKey) => calls(ep.client, holder).revoke(k.id),
    onSuccess: (_r, k) => {
      setAsked(null);
      toast.success(`${k.name} revoked`, "Apps stop taking it within a minute.");
    },
    onSettled: () => void qc.invalidateQueries({ queryKey: listKey(holder) }),
  });
  const columns: Column<ApiKey>[] = [
    {
      id: "name",
      header: "Name",
      priority: 1,
      cell: (k) => (
        <div className="min-w-0 py-1">
          <div className="font-medium break-words text-fg">{k.name}</div>
          <div className="text-small break-words text-fg-muted">{k.permissions.join(", ")}</div>
        </div>
      ),
    },
    { id: "app", header: "App", cell: (k) => k.app_name },
    ...(holder ? [] : [{ id: "organisation", header: "Organisation", cell: (k: ApiKey) => k.tenant_name }]),
    { id: "key", header: "Key", cell: (k) => <span className="font-mono text-small whitespace-nowrap">{k.prefix}…</span> },
    { id: "expires", header: "Expires", cell: (k) => (over(k) ? <Badge tone="warning">expired</Badge> : formatDate(k.expires_at)) },
    { id: "used", header: "Last used", cell: (k) => (k.last_used_at ? formatDate(k.last_used_at) : "never") },
  ];
  return (
    <>
      <DataTable
        label="API keys"
        columns={columns}
        rows={rows}
        rowKey={(k) => k.id}
        rowName={(k) => k.name}
        empty={
          <EmptyState icon={<KeyRound />} title="No API keys">
            {holder ? `${holder.name} has none in this organisation.` : "Make one for a script that uses an app for you."}
          </EmptyState>
        }
        actions={(k) => [
          {
            label: "Revoke",
            danger: true,
            onSelect: () => {
              revoke.reset();
              setAsked(k);
            },
          },
        ]}
      />
      <ConfirmDialog
        open={asked !== null}
        onClose={() => setAsked(null)}
        onConfirm={() => asked && revoke.mutate(asked)}
        loading={revoke.isPending}
        danger
        title={`Revoke ${asked?.name ?? ""}?`}
        description={`Scripts that use it stop working in ${asked?.app_name ?? "the app"} within a minute. This cannot be undone.`}
        confirmLabel="Revoke key"
        error={revoke.error && errorText(revoke.error)}
      />
    </>
  );
}

const lives = (max: number) => {
  const days = [30, 90, 365].filter((d) => d <= max);
  return days.includes(max) ? days : [...days, max].sort((a, b) => a - b);
};

/** The form of a new key. What is made goes to onMade and is kept nowhere else. */
export function NewKeyDialog({ holder, onClose, onMade }: { holder?: Holder; onClose: () => void; onMade: (secret: Once) => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const tenants = useTenants();
  const mine = (tenants.data ?? []).filter((t: MyTenant) => t.status === "active");
  const [chosen, setChosen] = useState("");
  const tid = holder?.tid ?? (chosen || (mine[0]?.id ?? ""));
  const [slug, setSlug] = useState("");
  const [name, setName] = useState("");
  const [ticked, setTicked] = useState<string[]>([]);
  const [days, setDays] = useState(0);
  const [missing, setMissing] = useState("");
  const options = useQuery({ queryKey: ["tenant", tid, "api-key-options", holder?.id ?? "me"], queryFn: () => calls(ep.client, holder).options(tid), enabled: !!tid, staleTime: 0 });
  const o = options.data;
  const app = o?.apps.find((a) => a.app === slug) ?? o?.apps[0];
  const life = o && (days && days <= o.max_days ? days : Math.min(90, o.max_days));
  const place = mine.find((t) => t.id === tid)?.name ?? "This organisation";
  // what is ticked belongs to one app of one organisation
  const forget = () => {
    setTicked([]);
    setMissing("");
  };
  const create = useMutation({
    // the answer holds the key: it goes to the dialog that shows it, and is not kept as the mutation's result
    mutationFn: async (body: NewKey) => {
      const made = await calls(ep.client, holder).create(tid, body);
      onClose();
      onMade({ title: `The API key ${made.name}`, label: "API key", value: made.key, hint: `Send it to ${made.app_name} as "Authorization: Bearer <key>".` });
    },
    onSettled: () => void qc.invalidateQueries({ queryKey: listKey(holder) }),
  });
  const refused = create.error;
  const stepUp = refused instanceof ApiError && refused.code === "insufficient-user-authentication";
  const open = !!(o?.allowed && app);
  return (
    <FormDialog
      open
      onClose={() => !create.isPending && onClose()}
      title={holder ? `New API key for ${holder.name}` : "New API key"}
      description={holder ? `It lets a script use one app as ${holder.name}.` : "It lets a script use one app as you."}
      submitLabel="Make key"
      loading={create.isPending}
      disabled={!open}
      error={missing || (refused ? errorText(refused) : null)}
      onSubmit={() => {
        if (!app || !life) return;
        if (!name.trim()) return setMissing("Give it a name.");
        if (!ticked.length) return setMissing("Tick at least one thing it may do.");
        setMissing("");
        create.mutate({ app: app.app, name: name.trim(), permissions: ticked, expires_in_days: life });
      }}
    >
      {holder ? null : (
        <Field label="Organisation">
          {(id) => (
            <Select
              id={id}
              value={tid}
              onChange={(e) => {
                setChosen(e.target.value);
                setSlug("");
                forget();
              }}
            >
              {mine.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
            </Select>
          )}
        </Field>
      )}
      {!tid && tenants.data ? <InlineAlert tone="info">You are not in any organisation yet.</InlineAlert> : null}
      {tid ? (
        <QueryView query={options} rows={3}>
          {({ allowed, max_days, apps }) =>
            !allowed ? (
              <InlineAlert tone="info">{place} does not allow API keys.</InlineAlert>
            ) : !app || !life ? (
              <InlineAlert tone="info">{holder ? `${holder.name} holds no role in an app here. Give it one first.` : `You hold no role in an app of ${place}.`}</InlineAlert>
            ) : (
              <>
                <Field label="App">
                  {(id) => (
                    <Select
                      id={id}
                      value={app.app}
                      onChange={(e) => {
                        setSlug(e.target.value);
                        forget();
                      }}
                    >
                      {apps.map((a) => (
                        <option key={a.app} value={a.app}>
                          {a.name}
                        </option>
                      ))}
                    </Select>
                  )}
                </Field>
                <Field label="Name" hint="What it is for, such as nightly export.">
                  {(id) => <Input id={id} maxLength={100} value={name} onChange={(e) => setName(e.target.value)} />}
                </Field>
                <fieldset className="flex flex-col gap-2">
                  <legend className="mb-2 text-body font-medium text-fg">What may it do?</legend>
                  {app.permissions.map((p) => (
                    <Checkbox
                      key={p.name}
                      label={p.name}
                      description={p.description}
                      checked={ticked.includes(p.name)}
                      onChange={(e) => setTicked((l) => (e.target.checked ? [...l, p.name] : l.filter((x) => x !== p.name)))}
                    />
                  ))}
                </fieldset>
                <Field label="Expires in" hint={max_days < 365 ? `${place} allows ${max_days} days at most.` : undefined}>
                  {(id) => (
                    <Select id={id} value={life} onChange={(e) => setDays(Number(e.target.value))}>
                      {lives(max_days).map((d) => (
                        <option key={d} value={d}>
                          {d === 365 ? "1 year" : d === 1 ? "1 day" : `${d} days`}
                        </option>
                      ))}
                    </Select>
                  )}
                </Field>
              </>
            )
          }
        </QueryView>
      ) : null}
      {stepUp ? <StepUpButton /> : null}
    </FormDialog>
  );
}

export function ApiKeys() {
  const { ep } = useApp();
  const keys = useQuery(keysQuery(ep.client));
  const [making, setMaking] = useState(false);
  const [secret, setSecret] = useState<Once | null>(null);
  return (
    <Section
      title="API keys"
      description="A key lets a script use one app as you, with only the permissions you tick. It stops working when you lose the permission or leave the organisation."
      action={
        <Button icon={<Plus aria-hidden className="size-4" />} onClick={() => setMaking(true)}>
          New key
        </Button>
      }
    >
      <QueryView query={keys} rows={2}>
        {(rows) => <KeyTable rows={rows} />}
      </QueryView>
      {making ? <NewKeyDialog onClose={() => setMaking(false)} onMade={setSecret} /> : null}
      <OnceDialog secret={secret} onClose={() => setSecret(null)} />
    </Section>
  );
}
