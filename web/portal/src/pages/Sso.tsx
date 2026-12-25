// SPDX-License-Identifier: Apache-2.0
import { lazy, Suspense, useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Check, CheckCircle2, Globe, KeyRound, Plus, RefreshCw } from "lucide-react";
import { AdminPage } from "../app/AdminPage";
import { CodeValue } from "../app/CodeValue";
import { useCommand } from "../app/commands";
import { useApp } from "../app/context";
import { keys, queries, useCurrentTenant } from "../app/queries";
import { useConnection } from "../app/sso";
import { Card, PageHeader, QueryView, errorText, formatDate, formatDateTime } from "../app/states";
import { ApiError } from "../lib/api";
import { cleared, prefill } from "../lib/prefill";
import { TENANT_ROLES, type SSOConnection, type SSOInput, type SSOProtocol, type TenantRole } from "../lib/types";
import { Badge, Button, ConfirmDialog, CopyField, cx, EmptyState, Field, FormDialog, Input, RadioCards, Section, Select, Switch, useToast } from "../ui";
import { usePageSearch } from "./usePageSearch";

const Guide = lazy(() => import("./sso/Guide").then((m) => ({ default: m.Guide })));

function DomainsSection() {
  const { ep } = useApp();
  const { tid, canManage, isOwner } = useCurrentTenant();
  const qc = useQueryClient();
  const toast = useToast();
  const [adding, setAdding] = useState<string | null>(null);
  const [error, setError] = useState("");
  const [removing, setRemoving] = useState<string | null>(null);
  const domains = useQuery(queries.domains(ep, tid));
  const refresh = () => qc.invalidateQueries({ queryKey: keys.domains(tid) });
  const add = useMutation({
    mutationFn: (d: string) => ep.addDomain(tid, d),
    onSuccess: () => {
      setAdding(null);
      void refresh();
    },
    onError: (e) => setError(errorText(e)),
  });
  const verify = useMutation({
    mutationFn: (d: string) => ep.verifyDomain(tid, d),
    onSuccess: (d) => toast.success(`${d.domain} is verified`),
    onError: (e, d) => {
      // 422 domain-not-verified is the expected answer until the record is published
      if (e instanceof ApiError && e.code === "domain-not-verified") {
        toast.info(`${d} is not verified yet`, `${e.detail}. DNS changes can take a while.`);
      } else toast.error("Couldn't check the domain", errorText(e));
    },
    onSettled: refresh, // the server records each check's error on the domain
  });
  const remove = useMutation({
    mutationFn: (d: string) => ep.deleteDomain(tid, d),
    onSuccess: () => {
      setRemoving(null);
      void refresh();
    },
    // the dialog says why, unless it was left meanwhile
    onError: (e, d) => void (removing !== d && toast.error("Couldn't remove", errorText(e))),
  });
  const startAdding = () => {
    setError("");
    setAdding("");
  };
  useCommand({ id: "domain.add", label: "Add domain", run: startAdding, when: canManage });
  return (
    <>
      <Section
        title="Verified domains"
        description="Sign-ins through your identity provider are accepted only for email addresses in domains you verify. Only owners remove a verified domain."
        action={
          canManage ? (
            <Button icon={<Plus aria-hidden className="size-3.5" />} onClick={startAdding}>
              Add domain
            </Button>
          ) : null
        }
      >
        <QueryView query={domains} forbidden="manage domains">
          {(list) =>
            list.length === 0 ? (
              <EmptyState icon={<Globe />} title="No domains yet" ask="empty">Add the domain your people's email addresses use, then publish the TXT record we show.</EmptyState>
            ) : (
              <ul className="flex flex-col gap-3">
                {list.map((d) => (
                  <li key={d.domain}>
                    <Card className="flex flex-col gap-3 p-4">
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex min-w-0 flex-wrap items-center gap-2 font-medium text-fg">
                          <span id={`domain-${d.domain}`} className="break-all">{d.domain}</span>
                          {d.verified ? (
                            <Badge tone="success" icon={<CheckCircle2 aria-hidden />}>verified</Badge>
                          ) : (
                            <Badge tone="warning">not verified</Badge>
                          )}
                        </div>
                        <div className="flex flex-wrap gap-1">
                          {canManage && !d.verified ? (
                            <Button size="sm" aria-describedby={`domain-${d.domain}`} icon={<RefreshCw aria-hidden className="size-3.5" />} loading={verify.isPending && verify.variables === d.domain} onClick={() => verify.mutate(d.domain)}>
                              Check now
                            </Button>
                          ) : null}
                          {isOwner || (canManage && !d.verified) ? (
                            <Button size="sm" variant="danger-ghost" aria-describedby={`domain-${d.domain}`} onClick={() => {
                                remove.reset();
                                setRemoving(d.domain);
                              }}>
                              Remove
                            </Button>
                          ) : null}
                        </div>
                      </div>
                      {d.verified ? (
                        <p className="text-small text-fg-muted">Verified {formatDate(d.verified_at)}</p>
                      ) : (
                        <>
                          <CopyField label="TXT record name" value={d.record_name} copyLabel="Copy TXT record name" />
                          <CopyField label="TXT record value" value={d.record_value} copyLabel="Copy TXT record value" />
                          {/* how the last check went */}
                          {d.last_error ? <p className="text-small break-words text-danger">{d.last_error}</p> : null}
                          {d.last_checked_at ? <p className="text-small text-fg-muted">Last checked {formatDateTime(d.last_checked_at)}</p> : null}
                        </>
                      )}
                    </Card>
                  </li>
                ))}
              </ul>
            )
          }
        </QueryView>
      </Section>
      <FormDialog
        open={adding !== null}
        onClose={() => setAdding(null)}
        title="Add a domain"
        description="You then publish a TXT record in its DNS to prove you control it."
        onSubmit={() => (adding?.trim() ? add.mutate(adding.trim().toLowerCase()) : setError("Enter a domain."))}
        submitLabel="Add"
        loading={add.isPending}
        error={error}
        fields={{ domain: /./ }}
      >
        {(errors) => (
          <Field label="Domain" error={errors.domain}>{(id) => <Input id={id} autoFocus placeholder="acme.com" value={adding ?? ""} onChange={(e) => setAdding(e.target.value)} />}</Field>
        )}
      </FormDialog>
      <ConfirmDialog
        open={removing !== null}
        onClose={() => setRemoving(null)}
        onConfirm={() => removing && remove.mutate(removing)}
        loading={remove.isPending}
        danger
        title={`Remove ${removing ?? ""}?`}
        description="Sign-ins through your identity provider stop being accepted for this domain."
        confirmLabel="Remove"
        error={remove.error && errorText(remove.error)}
      />
    </>
  );
}

/** Where setting up single sign-on stands: three steps, the first not yet taken marked as next. */
function SetupSteps() {
  const { ep } = useApp();
  const { tid } = useCurrentTenant();
  const domains = useQuery(queries.domains(ep, tid));
  const conn = useConnection(tid);
  if (!domains.data || conn.data === undefined) return null;
  const steps = [
    { title: "Verify a domain", done: domains.data.some((d) => d.verified), how: "Add your domain above, publish its TXT record, then check it." },
    { title: "Connect the provider", done: !!conn.data, how: "An owner connects your identity provider below." },
    {
      title: "Require single sign-on",
      done: !!conn.data?.sso_only,
      how: (
        <>
          Optional. An owner turns it on{" "}
          <Link to="/t/$tid/settings" params={{ tid }} className="text-accent-text underline">
            in Settings
          </Link>
          .
        </>
      ),
    },
  ];
  const next = steps.findIndex((s) => !s.done);
  return (
    <ol aria-label="Set-up steps" className="mb-1 grid gap-2 sm:grid-cols-3">
      {steps.map((s, i) => (
        <li
          key={s.title}
          aria-current={i === next ? "step" : undefined}
          className={cx("flex flex-col gap-1 rounded-md border p-3", i === next ? "border-accent bg-accent-subtle" : "border-border bg-bg-elevated")}
        >
          <span className="flex items-center gap-2 text-small font-medium text-fg">
            {s.done ? <Check aria-hidden className="size-4 shrink-0 text-success" /> : <span aria-hidden className="tabular">{i + 1}.</span>}
            {s.title}
          </span>
          <span className="text-small text-fg-muted">
            <span className={cx("font-medium", i === next && "text-fg")}>{s.done ? "done" : i === next ? "next step" : "later"}</span>
            {i === next ? <span className="block text-fg">{s.how}</span> : null}
          </span>
        </li>
      ))}
    </ol>
  );
}

const blank: SSOInput = { protocol: "oidc", display_name: "", discovery_url: "", client_id: "", client_secret: "", metadata_url: "", default_tenant_role: "member" };
/** The most maturad takes as metadata_xml. */
const METADATA_LIMIT = 256 * 1024;
type MetadataSource = "address" | "file";
const uploaded = (c: SSOConnection | null) => c?.config.metadata_source === "file";

const people = (n: number, one: string, many: string) => (n === 1 ? `1 person ${one}` : `${n} people ${many}`);

/** Whether the groups people have at the identity provider give roles, and those that arrived. */
function SignInGroups({ tid, connection: c }: { tid: string; connection: SSOConnection }) {
  const claim = c.config.groups_claim;
  const seen = c.sign_in_groups;
  return (
    <section aria-label="Roles from groups" className="flex flex-col gap-2 border-t border-border pt-3 text-body text-fg-muted">
      <p className="font-medium text-fg">Roles from groups</p>
      {!claim ? (
        <p>Not in use. While single sign-on is required, the groups people have at your identity provider can give them roles here.</p>
      ) : (
        <>
          <p>
            Read from <code className="font-mono text-small break-all text-fg">{claim}</code>. {seen ? people(seen.people, "has groups from their last sign-in.", "have groups from their last sign-in.") : null}
          </p>
          {seen?.groups.length ? (
            <ul aria-label="Groups that arrived" className="flex max-h-60 flex-col gap-1 overflow-y-auto" tabIndex={0}>
              {seen.groups.map((g) => (
                <li key={g.name} className="break-words">
                  <span className="text-fg">{g.name}</span> · {people(g.people, "", "").trim()}
                </li>
              ))}
              {seen.more ? <li>and others</li> : null}
            </ul>
          ) : null}
          <p>
            Map a group to a role under{" "}
            <Link to="/t/$tid/scim" params={{ tid }} className="text-accent-text underline">
              Directory sync
            </Link>
            , Group to role mappings.
          </p>
          <p>
            When someone's groups change at your identity provider, Matura learns it at their next sign-in. Until then they keep the roles they had, and so do their API keys. The session times in{" "}
            <Link to="/t/$tid/settings" params={{ tid }} className="text-accent-text underline">
              Settings
            </Link>{" "}
            decide how long that can be.
          </p>
        </>
      )}
    </section>
  );
}

function ConnectionSection() {
  const { ep } = useApp();
  const { tid, isOwner } = useCurrentTenant();
  const qc = useQueryClient();
  const toast = useToast();
  // undefined until it is first opened: it is loaded then, and stays, so that closing it gives the focus back
  const [guide, setGuide] = useState<boolean>();
  const [form, setForm] = useState<SSOInput | null>(null);
  // the connection as it was when its form was opened; null: a new one is connected
  const [editing, setEditing] = useState<SSOConnection | null>(null);
  // SAML: where the identity provider's metadata comes from
  const [source, setSource] = useState<MetadataSource>("address");
  const [file, setFile] = useState<File | null>(null);
  const [error, setError] = useState("");
  const [removing, setRemoving] = useState(false);
  const conn = useConnection(tid);
  // directory sync is on while a token is in use; asked for when a connection is edited
  const tokens = useQuery({ ...queries.scimTokens(ep, tid), enabled: isOwner && editing !== null });
  const synced = !!tokens.data?.items.some((t) => !t.expires_at || Date.parse(t.expires_at) > Date.now());
  const path = `/v1/tenants/${encodeURIComponent(tid)}/sso`;
  const read = () => qc.invalidateQueries({ queryKey: keys.sso(tid) });
  const save = useMutation({
    mutationFn: async ({ metadata, ...body }: SSOInput & { metadata?: File }) => {
      if (metadata) {
        body.metadata_xml = await metadata.text().catch(() => {
          throw new Error("Couldn't read the file. Choose it again.");
        });
      }
      return editing ? ep.client.request<SSOConnection>("PUT", path, { body, version: editing.version }) : ep.createSSO(tid, body);
    },
    onSuccess: () => {
      setForm(null);
      void read();
      if (editing) toast.success("Identity provider saved");
      else toast.success("Identity provider connected", "Finish the setup on your identity provider with the values shown.");
    },
    onError: (e) => {
      const stale = e instanceof ApiError && e.status === 412;
      if (stale) void read();
      setError(stale ? "Someone else changed this connection meanwhile. Cancel, check it, and edit it again." : errorText(e));
    },
  });
  const join = useMutation({
    mutationFn: ({ on, version }: { on: boolean; version: number }) => ep.client.patch<SSOConnection>(path, { jit_provisioning: on ? "on" : "off" }, version),
    // the answer does not count the groups again
    onSuccess: (c) => qc.setQueryData<SSOConnection | null>(keys.sso(tid), (was) => ({ ...c, sign_in_groups: was?.sign_in_groups })),
    onError: (e) => {
      void read();
      toast.error("Couldn't change the setting", errorText(e));
    },
  });
  const remove = useMutation({
    mutationFn: () => ep.deleteSSO(tid),
    onSuccess: () => {
      setRemoving(false);
      void qc.invalidateQueries({ queryKey: keys.sso(tid) });
    },
    // the dialog says why, unless it was left meanwhile
    onError: (e) => void (!removing && toast.error("Couldn't disconnect", errorText(e))),
  });
  const set = (k: keyof SSOInput, v: string) => setForm((f) => (f ? { ...f, [k]: v } : f));
  const openForm = (c: SSOConnection | null, values: SSOInput) => {
    setError("");
    setEditing(c);
    setSource(uploaded(c) ? "file" : "address");
    setFile(null);
    setForm(values);
  };
  const startConnecting = () => openForm(null, { ...blank });
  const connectFromGuide = (protocol: SSOProtocol) => {
    setGuide(false);
    openForm(null, { ...blank, protocol });
    if (protocol === "saml") setSource("file"); // the steps end with one
  };
  const startEditing = (c: SSOConnection) => {
    openForm(c, {
      protocol: c.protocol,
      display_name: c.display_name,
      discovery_url: c.config.discovery_url ?? "",
      client_id: c.config.client_id ?? "",
      client_secret: "",
      metadata_url: c.config.metadata_url ?? "",
      default_tenant_role: c.default_tenant_role,
      groups_claim: c.config.groups_claim ?? "",
    });
  };
  // a link may open the form with values that are no secret: they are taken once, and leave the address
  const [search, setSearch] = usePageSearch<{ connect?: boolean }>();
  const known = conn.data !== undefined;
  const unconnected = conn.data === null;
  useEffect(() => {
    if (!search.connect || !known) return;
    if (isOwner && unconnected) {
      openForm(null, { ...blank, ...(prefill("sso", search).values as Partial<SSOInput>) });
    }
    setSearch({ connect: false, ...cleared("sso") });
  }, [search.connect, known, unconnected, isOwner]);
  const submit = () => {
    if (!form) return;
    setError("");
    if (!form.display_name.trim()) return setError("Give the connection a name your people recognise.");
    const body: SSOInput = { protocol: form.protocol, display_name: form.display_name.trim(), default_tenant_role: form.default_tenant_role };
    const claim = form.groups_claim?.trim() ?? "";
    if (editing && claim !== (editing.config.groups_claim ?? "")) body.groups_claim = claim;
    if (form.protocol === "oidc") {
      const secret = form.client_secret?.trim() ? form.client_secret : undefined;
      if (!form.discovery_url?.trim() || !form.client_id?.trim()) return setError("Issuer URL and client ID are required.");
      if (!secret && !editing) return setError("The client secret is required.");
      Object.assign(body, { discovery_url: form.discovery_url.trim(), client_id: form.client_id.trim(), ...(secret ? { client_secret: secret } : {}) });
    } else if (source === "file") {
      if (!file && !uploaded(editing)) return setError("Choose the identity provider's metadata file.");
      if (file && file.size > METADATA_LIMIT) return setError("That file is larger than 256 kB. SAML metadata is usually under 50 kB.");
      if (file) return save.mutate({ ...body, metadata: file });
    } else {
      if (!form.metadata_url?.trim()) return setError("The identity provider's metadata URL is required.");
      body.metadata_url = form.metadata_url.trim();
    }
    save.mutate(body);
  };
  return (
    <>
      <Section
        title="Identity provider"
        description={isOwner ? undefined : "Only owners can connect or disconnect it, because it decides who can sign in as your people."}
      >
        <SetupSteps />
        <QueryView query={conn} forbidden="manage single sign-on">
          {(c) =>
            !c ? (
              <EmptyState
                icon={<KeyRound />}
                title="Not connected"
                action={
                  <div className="flex flex-wrap justify-center gap-2">
                    {isOwner ? <Button variant="primary" icon={<Plus aria-hidden className="size-3.5" />} onClick={startConnecting}>Connect an identity provider</Button> : null}
                    <Button onClick={() => setGuide(true)}>Set-up steps</Button>
                  </div>
                }
              >
                Okta, Microsoft Entra ID, Google Workspace, JumpCloud or any OIDC or SAML provider.
              </EmptyState>
            ) : (
              <Card className="flex flex-col gap-3 p-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex min-w-0 flex-wrap items-center gap-2 font-medium text-fg">
                    <span className="break-words">{c.display_name}</span>
                    <Badge>{c.protocol.toUpperCase()}</Badge>
                    <Badge tone="success" icon={<CheckCircle2 aria-hidden />}>connected</Badge>
                  </div>
                  {isOwner ? (
                    <div className="flex gap-1">
                      <Button size="sm" onClick={() => startEditing(c)}>
                        Edit
                      </Button>
                      <Button
                        size="sm"
                        variant="danger-ghost"
                        onClick={() => {
                          remove.reset();
                          setRemoving(true);
                        }}
                      >
                        Disconnect
                      </Button>
                    </div>
                  ) : null}
                </div>
                <p className="text-body text-fg-muted">
                  Give these to your identity provider's administrator, or send the{" "}
                  <button type="button" className="rounded-sm text-accent-text underline" onClick={() => setGuide(true)}>
                    Set-up steps
                  </button>
                  .{" "}
                  {c.jit_provisioning === "off" ? (
                    "Only people who are members already get in through it."
                  ) : (
                    <>
                      New people join as <strong>{c.default_tenant_role}</strong>.
                    </>
                  )}
                </p>
                <dl className="flex flex-col gap-3">
                  {[
                    [c.protocol === "saml" ? "Assertion consumer service URL" : "Redirect URI", c.redirect_uri],
                    ["Entity ID", c.entity_id],
                    ["Service provider metadata", c.metadata_url],
                    ["Sign-in hint (kc_idp_hint)", c.idp_hint],
                  ].map(([label, value]) =>
                    value ? (
                      <div key={label} className="flex flex-col gap-1">
                        <dt className="text-small text-fg-muted">{label}</dt>
                        <dd className="min-w-0">
                          <CodeValue value={value} copyLabel={`Copy ${label}`} />
                        </dd>
                      </div>
                    ) : null,
                  )}
                </dl>
                {uploaded(c) ? (
                  <p className="text-body text-fg-muted">
                    Metadata: uploaded on {formatDate(c.config.metadata_uploaded_at)}. It is not read again by itself: upload the new file when your identity provider's certificate changes.
                  </p>
                ) : null}
                {c.certificate_expires_at ? (
                  <p className="text-body text-fg-muted">Your identity provider's signing certificate expires on {formatDate(c.certificate_expires_at)}.</p>
                ) : null}
                <SignInGroups tid={tid} connection={c} />
                {isOwner ? (
                  <Switch
                    className="border-t border-border pt-3"
                    label="Create accounts at first sign-in"
                    description="People in your verified domains join this organisation the first time they sign in through it. Turned off, invite them first, or sync them from your directory."
                    checked={join.isPending ? join.variables.on : c.jit_provisioning !== "off"}
                    disabled={join.isPending}
                    onChange={(on) => join.mutate({ on, version: c.version })}
                  />
                ) : null}
              </Card>
            )
          }
        </QueryView>
      </Section>
      {guide !== undefined && conn.data !== undefined ? (
        <Suspense fallback={null}>
          <Guide open={guide} connection={conn.data} onClose={() => setGuide(false)} onConnect={connectFromGuide} />
        </Suspense>
      ) : null}
      <FormDialog
        open={form !== null}
        onClose={() => setForm(null)}
        title={editing ? "Edit the identity provider" : "Connect an identity provider"}
        description={
          editing
            ? "People stay connected to their accounts. To change between OpenID Connect and SAML, disconnect it and connect again."
            : "Verify your domains first: only their addresses can sign in through it."
        }
        size="lg"
        onSubmit={submit}
        submitLabel={editing ? "Save" : "Connect"}
        loading={save.isPending}
        error={error}
      >
        {editing ? null : (
          <Field label="Protocol">
            {(id) => (
              <Select id={id} value={form?.protocol ?? "oidc"} onChange={(e) => {
                  set("protocol", e.target.value as SSOProtocol);
                  setFile(null);
                }}>
                <option value="oidc">OpenID Connect</option>
                <option value="saml">SAML 2.0</option>
              </Select>
            )}
          </Field>
        )}
        <Field label="Name shown on the sign-in page">{(id) => <Input id={id} autoFocus placeholder="Acme Okta" value={form?.display_name ?? ""} onChange={(e) => set("display_name", e.target.value)} />}</Field>
        {form?.protocol === "saml" ? (
          <>
            <RadioCards
              label="Identity provider metadata"
              options={[
                { value: "address", label: "Address", description: "Read from your identity provider." },
                { value: "file", label: "File", description: "For metadata that is not on the internet." },
              ]}
              value={source}
              onChange={(v) => {
                setSource(v);
                setFile(null); // the file field comes back empty
              }}
            />
            {source === "address" ? (
              <Field label="Identity provider metadata URL" hint="Okta: Sign On tab → Metadata URL. Entra: App Federation Metadata Url.">
                {(id) => <Input id={id} placeholder="https://…/metadata" value={form.metadata_url ?? ""} onChange={(e) => set("metadata_url", e.target.value)} />}
              </Field>
            ) : (
              <Field
                label={uploaded(editing) ? "Upload a new file" : "Metadata file"}
                hint={uploaded(editing) ? "Without a file, the metadata you uploaded stays." : "Download the metadata file (XML) from your identity provider."}
              >
                {(id) => <Input id={id} type="file" accept=".xml,application/xml,text/xml" className="h-auto py-1.5 file:mr-3 file:rounded-sm file:border file:border-border-strong file:bg-bg-muted file:px-2 file:text-fg pointer-coarse:h-auto" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />}
              </Field>
            )}
          </>
        ) : (
          <>
            <Field label="Issuer URL" hint="Or its /.well-known/openid-configuration address.">
              {(id) => <Input id={id} placeholder="https://acme.okta.com" value={form?.discovery_url ?? ""} onChange={(e) => set("discovery_url", e.target.value)} />}
            </Field>
            <Field label="Client ID">{(id) => <Input id={id} value={form?.client_id ?? ""} onChange={(e) => set("client_id", e.target.value)} />}</Field>
            <Field label="Client secret" hint={editing ? "Leave empty to keep the current secret." : "Stored encrypted under your organisation's key; never shown again."}>
              {(id) => <Input id={id} type="password" autoComplete="off" value={form?.client_secret ?? ""} onChange={(e) => set("client_secret", e.target.value)} />}
            </Field>
          </>
        )}
        <Field label="Role for people who join through it">
          {(id) => (
            <Select id={id} value={form?.default_tenant_role ?? "member"} onChange={(e) => set("default_tenant_role", e.target.value as TenantRole)}>
              {TENANT_ROLES.filter((r) => r !== "owner").map((r) => <option key={r} value={r}>{r}</option>)}
            </Select>
          )}
        </Field>
        {editing ? (
          <Field
            label="Groups claim or attribute"
            hint={
              !editing.sso_only
                ? "Turn on Require single sign-on first. Roles from groups are only right when every sign-in brings them."
                : synced
                  ? "Directory sync is on, so groups come from there."
                  : "The name under which your identity provider sends a person's groups at sign-in, for example groups. Leave it empty if you use directory sync or give roles by hand."
            }
          >
            {/* one that is set can always be taken out */}
            {(id) => <Input id={id} maxLength={255} disabled={!editing.config.groups_claim && (!editing.sso_only || synced)} value={form?.groups_claim ?? ""} onChange={(e) => set("groups_claim", e.target.value)} />}
          </Field>
        ) : null}
      </FormDialog>
      <ConfirmDialog
        open={removing}
        onClose={() => setRemoving(false)}
        onConfirm={() => remove.mutate()}
        loading={remove.isPending}
        danger
        title="Disconnect the identity provider?"
        description="People who signed in through it keep their accounts but must use another sign-in method."
        confirmLabel="Disconnect"
        error={remove.error && errorText(remove.error)}
      />
    </>
  );
}

export function SsoPage() {
  return (
    <AdminPage title="Single sign-on" what="manage single sign-on">
      <div className="max-w-form">
        <PageHeader title="Single sign-on" description="Let your people sign in with your company's identity provider." />
        <div className="flex flex-col gap-8">
          <DomainsSection />
          <ConnectionSection />
        </div>
      </div>
    </AdminPage>
  );
}
