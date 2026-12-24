// SPDX-License-Identifier: Apache-2.0
// What an operator does with an app's declared data map (ADR 0012 section 7.2): how the app keeps organisations apart
// and the evidence for it, the read-only login Matura counts rows with, the approval of the map, the isolation check
// and the runs. A chunk of its own, loaded when an app page opens, so that the operator area stays within its budget.
// The password of a login is typed into one field, sent in one request and kept nowhere: not in the query cache, not in
// storage, not shown again.
import { useState, type ReactNode } from "react";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Database, Play, ShieldCheck } from "lucide-react";
import { IsolationBadge } from "../app/Isolation";
import { ErrorState, QueryView, errorText, formatDateTime, relative } from "../app/states";
import { checkSentence, type DataCheck } from "../lib/bindings";
import { Badge, Button, Card, ConfirmDialog, CopyField, DataTable, DescriptionList, Dialog, EmptyState, Field, FormDialog, InfiniteList, Input, Section, Select, TableSkeleton, useToast, type Column } from "../ui";
import { auditChanged, operatorKeys, useOperatorApi, type DataLogin, type DataRun, type DataService, type IsolationMark, type IsolationOperator, type NewDataLogin } from "./api";

const markName: Record<string, string> = {
  current: "Counts",
  out_of_date: "Out of date",
  failed: "Does not count: failed",
  other_version: "Does not count: another version",
  incomplete: "Does not count: incomplete",
  none: "Nothing recorded",
  app_protected: "Protected by the app's code",
  not_applicable: "Not applicable",
  unchecked: "Does not count: recorded unchecked",
  leak: "Found a problem: caps the level",
};

/** The words for the codes a connection test answers (ADR 0012 section 4.6). */
const loginCode: Record<string, string> = {
  unreachable: "Matura could not reach the server",
  "login-refused": "the server refused the login",
  superuser: "the login is a superuser, which row-level security does not apply to",
  bypassrls: "the login can bypass row-level security",
  "owns-table": "the login owns a mapped table, or belongs to a role that does",
  "can-truncate": "the login may empty a table",
  "can-insert": "the login may add rows",
  "can-create": "the login may create objects",
  "can-write": "the login may change or delete rows: a counting login must only read",
  plan: "the data map does not fit the database",
  "not-proven": "no organisation holds a row this login can see yet; each check shows again, table by table, that it sees the rows",
};

const when = (iso: string | null | undefined) => (iso ? formatDateTime(iso) : "never");

function Marks({ level }: { level: IsolationOperator }) {
  const rows: { id: string; name: string; mark: IsolationMark; extra: ReactNode }[] = [
    {
      id: "probes",
      name: "Tested from outside (conformance kit)",
      mark: level.probes,
      extra: level.probes.at ? (
        <>
          {level.probes.kinds ? `${level.probes.kinds} kind${level.probes.kinds === 1 ? "" : "s"} of record. ` : ""}
          Kit {level.probes.kit_version || "unknown"}
          {level.probes.build ? `, build ${level.probes.build} (named by whoever recorded the run)` : ""}.
          {level.probes.recorded_by ? ` Recorded by ${level.probes.recorded_by}.` : ""}
        </>
      ) : null,
    },
    { id: "database", name: "Checked in the app's database", mark: level.database, extra: null },
    { id: "separate", name: "Separate storage made by Matura", mark: level.separate_storage, extra: null },
  ];
  const cols: Column<(typeof rows)[number]>[] = [
    { id: "name", header: "Evidence", priority: 1, cell: (r) => <span className="font-medium text-fg">{r.name}</span> },
    {
      id: "held",
      header: "Counts for the level",
      cell: (r) => <Badge tone={r.mark.held ? "success" : r.mark.status === "none" || r.mark.status === "not_applicable" ? "neutral" : "warning"}>{r.mark.held ? "Yes" : "No"}</Badge>,
    },
    { id: "status", header: "State", cell: (r) => markName[r.mark.status] ?? r.mark.status },
    { id: "at", header: "Made", className: "text-fg-muted", cell: (r) => (r.mark.at ? formatDateTime(r.mark.at) : "—") },
    {
      id: "detail",
      header: "Detail",
      cell: (r) => (
        <div className="max-w-md py-1 text-small break-words">
          {r.mark.held ? null : r.mark.reason ? <span>Not counted: {r.mark.reason}</span> : null}
          {!r.mark.held && r.mark.fix ? <div>To make it count: {r.mark.fix}</div> : null}
          {r.extra ? <div className="text-fg-muted">{r.extra}</div> : null}
        </div>
      ),
    },
  ];
  return <DataTable label="Evidence behind the level" rows={rows} rowKey={(r) => r.id} columns={cols} />;
}

function Level({ slug }: { slug: string }) {
  const api = useOperatorApi();
  const iso = useQuery({ queryKey: operatorKeys.appIsolation(slug), queryFn: () => api.appIsolation(slug) });
  return (
    <Section
      title="Separation between organisations"
      label="Separation between organisations"
      description="How this app keeps organisations apart, as far as dated evidence shows. Evidence older than 30 days, for another version of the manifest or the data map, or with a failed check does not count."
    >
      <QueryView query={iso} rows={2}>
        {(d) =>
          d.level ? (
            <Card className="flex flex-col gap-3 p-4">
              <div className="flex flex-wrap items-center gap-2">
                <IsolationBadge level={d.level.level} label={d.level.label} />
                <span className="text-body text-fg">{d.level.line}</span>
              </div>
              <Marks level={d.level} />
              {d.level.notes.length ? (
                <ul aria-label="Evidence that does not count" className="flex list-disc flex-col gap-0.5 pl-5 text-body text-fg-muted">
                  {d.level.notes.map((n) => (
                    <li key={n}>{n}</li>
                  ))}
                </ul>
              ) : null}
              <div className="text-body text-fg-muted">
                <p className="font-medium text-fg">Not covered by this level</p>
                <ul aria-label="Not covered by this level" className="flex list-disc flex-col gap-0.5 pl-5">
                  {d.level.not_covered.map((n) => (
                    <li key={n}>{n}</li>
                  ))}
                </ul>
              </div>
              <p className="text-small text-fg-muted">
                A test from outside is reported by whoever ran the kit, about the copy of the app they tested: Matura checks the manifest and the time when it records it, not the run itself. Matura's hash of the manifest it holds is{" "}
                <span className="font-mono break-all">{d.level.manifest_hash}</span>.
              </p>
            </Card>
          ) : null
        }
      </QueryView>
    </Section>
  );
}

/** The login registered for counting, as the form takes it. */
const emptyLogin: NewDataLogin = { host: "", port: 5432, database: "", username: "", password: "", sslmode: "require" };

function LoginDialog({ slug, service, open, onClose, onDone }: { slug: string; service: string; open: boolean; onClose: () => void; onDone: () => void }) {
  const api = useOperatorApi();
  const toast = useToast();
  const [form, setForm] = useState<NewDataLogin>(emptyLogin);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const set = (k: keyof NewDataLogin) => (e: { target: { value: string } }) => setForm((f) => ({ ...f, [k]: k === "port" ? Number(e.target.value) || 0 : e.target.value }));
  const close = () => {
    setForm(emptyLogin); // the password is gone with the dialog
    setError("");
    onClose();
  };
  // a plain request, not a mutation: the query library would keep what was sent, and the password is not to be kept
  const submit = async () => {
    if (!form.host.trim() || !form.database.trim() || !form.username.trim() || !form.password) return setError("Give the host, database, user name and password.");
    setBusy(true);
    setError("");
    try {
      await api.putCheckLogin(slug, service, { ...form, host: form.host.trim(), database: form.database.trim(), username: form.username.trim() });
      toast.success("Login registered", "Test it before Matura relies on it.");
      setForm(emptyLogin);
      onDone();
      onClose();
    } catch (e) {
      setForm((f) => ({ ...f, password: "" }));
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <FormDialog
      open={open}
      onClose={close}
      title={`Register the counting login for ${service}`}
      description="A login Matura counts rows with in the app's own database. It must only read: key columns, from the grants Matura prints. Registering it again replaces the password."
      submitLabel="Register login"
      loading={busy}
      onSubmit={() => void submit()}
      error={error || undefined}
      fields={{ host: /host|address/i, password: /password/i }}
    >
      {(errors) => (
        <>
          <Field label="Host" error={errors.host}>
            {(id) => <Input id={id} value={form.host} onChange={set("host")} autoFocus autoComplete="off" spellCheck={false} />}
          </Field>
          <Field label="Port">{(id) => <Input id={id} type="number" min={1} max={65535} value={form.port || ""} onChange={set("port")} />}</Field>
          <Field label="Database">{(id) => <Input id={id} value={form.database} onChange={set("database")} autoComplete="off" spellCheck={false} />}</Field>
          <Field label="User name">{(id) => <Input id={id} value={form.username} onChange={set("username")} autoComplete="off" spellCheck={false} />}</Field>
          <Field label="Password" hint="Sent once and stored sealed. It is never shown again." error={errors.password}>
            {(id) => <Input id={id} type="password" value={form.password} onChange={set("password")} autoComplete="new-password" spellCheck={false} />}
          </Field>
          <Field label="Connection security">
            {(id) => (
              <Select id={id} value={form.sslmode} onChange={set("sslmode")}>
                {["require", "verify-full", "verify-ca", "prefer", "allow", "disable"].map((m) => (
                  <option key={m}>{m}</option>
                ))}
              </Select>
            )}
          </Field>
        </>
      )}
    </FormDialog>
  );
}

function GrantsDialog({ slug, service, open, onClose }: { slug: string; service: string; open: boolean; onClose: () => void }) {
  const api = useOperatorApi();
  const [role, setRole] = useState("matura_check");
  const [text, setText] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const show = async () => {
    setBusy(true);
    setError("");
    try {
      setText(await api.dataGrants(slug, service, role.trim()));
    } catch (e) {
      setText("");
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog open={open} onClose={onClose} title={`Grants for the counting login of ${service}`} description="Statements that make a login with the least it needs: it reads the key columns of the mapped tables and nothing else. Matura never runs them: you or the app's developer do, with the database's own tools." size="lg" footer={<Button onClick={onClose}>Close</Button>}>
      <div className="flex items-end gap-2">
        <div className="min-w-0 flex-1">
          <Field label="Name of the database role" hint="One plain name, up to 63 characters.">
            {(id) => <Input id={id} value={role} onChange={(e) => setRole(e.target.value)} autoComplete="off" spellCheck={false} />}
          </Field>
        </div>
        <Button onClick={() => void show()} loading={busy} disabled={!role.trim()}>
          Print statements
        </Button>
      </div>
      {error ? (
        <p role="alert" className="text-body text-danger">
          {error}
        </p>
      ) : null}
      {text ? <CopyField label="Statements" value={text} copyLabel="Copy statements" hint="Check them against your own rules before you run them." /> : null}
    </Dialog>
  );
}

function LoginPanel({ slug, svc, onChanged }: { slug: string; svc: DataService; onChanged: () => void }) {
  const api = useOperatorApi();
  const toast = useToast();
  const [registering, setRegistering] = useState(false);
  const [removing, setRemoving] = useState(false);
  const [grants, setGrants] = useState(false);
  const [testing, setTesting] = useState(false);
  const [removeBusy, setRemoveBusy] = useState(false);
  const login: DataLogin | undefined = svc.logins.find((l) => l.purpose === "check");
  const test = async () => {
    setTesting(true);
    try {
      const r = await api.testCheckLogin(slug, svc.service);
      if (r.login.status === "ok") toast.success("The login works", "It is a read-only login Matura may count with.");
      else toast.error("The login is not usable yet", "See what the test found below.");
    } catch (e) {
      toast.error("The test could not be made", errorText(e));
    } finally {
      setTesting(false);
      onChanged();
    }
  };
  const codes = login?.test_result?.codes ?? [];
  return (
    <div className="flex flex-col gap-2">
      <h4 className="text-small font-medium text-fg">Counting login</h4>
      {login ? (
        <>
          <DescriptionList
            items={[
              { label: "Address", value: `${login.host}:${login.port}, database ${login.database}`, mono: true },
              { label: "User name", value: login.username, mono: true },
              { label: "Password", value: <span className="text-fg-muted">sealed, fingerprint {login.secret_fingerprint}</span> },
              { label: "Connection", value: login.sslmode },
              {
                label: "Test",
                value: (
                  <span className="inline-flex flex-wrap items-center gap-2">
                    <Badge tone={login.status === "ok" ? "success" : login.status === "failing" ? "danger" : "neutral"}>{login.status === "untested" ? "not tested" : login.status === "ok" ? "usable" : "not usable"}</Badge>
                    <span className="text-fg-muted">{login.tested_at ? `tested ${relative(login.tested_at)}` : "never tested"}</span>
                  </span>
                ),
              },
              { label: "Seen to read a row", value: login.proven_at ? `${when(login.proven_at)}${login.proven_hash === svc.hash ? "" : " (for an earlier map)"}` : "not yet" },
            ]}
          />
          {codes.length ? (
            <ul aria-label="What the test found" className="flex list-disc flex-col gap-0.5 pl-5 text-body text-fg-muted">
              {codes.map((c) => (
                <li key={c}>{loginCode[c] ?? c}</li>
              ))}
            </ul>
          ) : null}
        </>
      ) : (
        <p className="text-body text-fg-muted">No login is registered. Without one Matura cannot count this app's rows or check its database.</p>
      )}
      <div className="flex flex-wrap gap-2">
        <Button size="sm" onClick={() => setRegistering(true)}>
          {login ? "Replace login" : "Register login"}
        </Button>
        {login ? (
          <Button size="sm" onClick={() => void test()} loading={testing}>
            Test login
          </Button>
        ) : null}
        <Button size="sm" variant="ghost" onClick={() => setGrants(true)}>
          Show grants
        </Button>
        {login ? (
          <Button size="sm" variant="danger-ghost" onClick={() => setRemoving(true)}>
            Remove login
          </Button>
        ) : null}
      </div>
      <LoginDialog slug={slug} service={svc.service} open={registering} onClose={() => setRegistering(false)} onDone={onChanged} />
      <GrantsDialog slug={slug} service={svc.service} open={grants} onClose={() => setGrants(false)} />
      <ConfirmDialog
        open={removing}
        onClose={() => setRemoving(false)}
        onConfirm={() => {
          setRemoveBusy(true);
          api
            .removeCheckLogin(slug, svc.service)
            .then(() => {
              toast.success("Login removed");
              setRemoving(false);
              onChanged();
            })
            .catch((e) => toast.error("Couldn't remove the login", errorText(e)))
            .finally(() => setRemoveBusy(false));
        }}
        loading={removeBusy}
        danger
        title={`Remove the counting login of ${svc.service}?`}
        description="Matura stops counting this app's rows. A deletion of an organisation then rests on the app's word, or on an operator's."
        confirmLabel="Remove login"
      />
    </div>
  );
}

function Approval({ slug, svc, onChanged }: { slug: string; svc: DataService; onChanged: () => void }) {
  const api = useOperatorApi();
  const toast = useToast();
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const who = svc.delete_by === "matura" ? "Matura deletes" : svc.delete_by === "agent" ? "Matura's agent beside the app deletes" : "the app deletes";
  return (
    <div className="flex flex-col gap-2">
      <h4 className="text-small font-medium text-fg">Approval of the map</h4>
      <p className="flex flex-wrap items-center gap-2 text-body text-fg-muted">
        {svc.approved ? <Badge tone="success">Approved</Badge> : <Badge tone="warning">{svc.approval ? "Changed since approved" : "Not approved"}</Badge>}
        {svc.approval ? <span>Last approval {relative(svc.approval.approved_at)}, for {svc.approval.map_hash === svc.hash ? "this map" : "an earlier map"}.</span> : <span>Nobody has approved this map.</span>}
      </p>
      {svc.approved ? null : (
        <div>
          <Button size="sm" onClick={() => setAsking(true)}>
            Approve this map
          </Button>
        </div>
      )}
      <ConfirmDialog
        open={asking}
        onClose={() => {
          setAsking(false);
          setError("");
        }}
        onConfirm={() => {
          setBusy(true);
          api
            .approveMap(slug, svc.service, svc.hash)
            .then(() => {
              toast.success("Map approved", `${slug}, service ${svc.service}`);
              setAsking(false);
              onChanged();
            })
            .catch((e) => setError(errorText(e)))
            .finally(() => setBusy(false));
        }}
        loading={busy}
        title={`Approve the data map of ${svc.service}?`}
        description={
          <>
            You approve what a deletion removes: {svc.tables} table{svc.tables === 1 ? "" : "s"}, {svc.delete_by === "app" ? "which the app deletes itself" : "which " + who + " when an organisation is deleted"}. An organisation's export of its app data follows the same map. The map has the hash{" "}
            <span className="font-mono break-all">{svc.hash}</span>. A change to the map needs a new approval.
          </>
        }
        confirmLabel="Approve this map"
        consequences={["Your name and the hash are recorded in the installation's audit log.", "This is your own decision: an operator's token cannot approve a map."]}
      >
        {error ? (
          <p role="alert" className="text-body text-danger">
            {error}
          </p>
        ) : null}
      </ConfirmDialog>
    </div>
  );
}

function Service({ slug, svc, hasRunning, onChanged }: { slug: string; svc: DataService; hasRunning: boolean; onChanged: () => void }) {
  const api = useOperatorApi();
  const toast = useToast();
  const [queued, setQueued] = useState(false);
  const login = svc.logins.find((l) => l.purpose === "check");
  const run = () => {
    setQueued(true);
    api
      .queueIsolationRun(slug, svc.service)
      .then(() => toast.success("Isolation check queued", "Matura makes it within a minute."))
      .catch((e) => toast.error("Couldn't queue the check", errorText(e)))
      .finally(() => {
        setQueued(false);
        onChanged();
      });
  };
  return (
    <Card className="flex flex-col gap-4 p-4" role="group" aria-label={`Service ${svc.service}`}>
      <div>
        <h3 className="text-body font-medium text-fg">{svc.service}</h3>
        <p className="text-small text-fg-muted">
          {svc.tables} table{svc.tables === 1 ? "" : "s"} in the map, deleted by {svc.delete_by === "matura" ? "Matura" : svc.delete_by === "agent" ? "Matura's agent" : "the app"}. Hash <span className="font-mono break-all">{svc.hash}</span>
        </p>
      </div>
      <Approval slug={slug} svc={svc} onChanged={onChanged} />
      <LoginPanel slug={slug} svc={svc} onChanged={onChanged} />
      <div className="flex flex-col gap-2">
        <h4 className="text-small font-medium text-fg">Isolation check</h4>
        <p className="text-body text-fg-muted">Looks in the app's database for tables without protection, a login that bypasses it, rows of no organisation, and policies that let one organisation see another's rows. It only reads.</p>
        <div>
          <Button size="sm" icon={<Play className="size-3.5" />} onClick={run} loading={queued} disabled={!login || hasRunning} title={!login ? "Register a counting login first" : hasRunning ? "A check is already waiting or running" : undefined}>
            Run isolation check
          </Button>
        </div>
      </div>
    </Card>
  );
}

const runResult = (r: DataRun) => (r.state === "queued" ? "queued" : r.state === "running" ? "running" : (r.result ?? r.state).replace("_", " "));

function RunReport({ id, onClose }: { id: string | null; onClose: () => void }) {
  const api = useOperatorApi();
  const run = useQuery({ queryKey: ["operator", "data-run", id], queryFn: () => api.dataRun(id!), enabled: !!id });
  return (
    <Dialog open={!!id} onClose={onClose} title="Report of the run" description="Names from the map, counts and codes. No row of the app's is in it." size="lg" footer={<Button onClick={onClose}>Close</Button>}>
      {run.data ? (
        <pre tabIndex={0} aria-label="Report" className="max-h-96 overflow-auto rounded-sm bg-bg-subtle p-3 font-mono text-caption whitespace-pre-wrap">
          {JSON.stringify({ result: run.data.result, report: run.data.report, operator_detail: run.data.operator_detail }, null, 2)}
        </pre>
      ) : run.isError ? (
        <ErrorState error={run.error} onRetry={() => void run.refetch()} />
      ) : (
        <p className="text-body text-fg-muted">Loading…</p>
      )}
    </Dialog>
  );
}

function Runs({ slug }: { slug: string }) {
  const api = useOperatorApi();
  const [open, setOpen] = useState<string | null>(null);
  const list = useInfiniteQuery({
    queryKey: operatorKeys.appRuns(slug),
    initialPageParam: "",
    queryFn: ({ pageParam }) => api.dataRuns({ app: slug, cursor: pageParam }),
    getNextPageParam: (p) => p.next_cursor || undefined,
  });
  const cols: Column<DataRun>[] = [
    { id: "kind", header: "Run", priority: 1, cell: (r) => <span className="font-medium text-fg">{r.kind === "plan" ? "Count before" : r.kind === "check" ? "Count" : r.kind === "isolation" ? "Isolation check" : r.kind === "vouch" ? "Operator's word" : r.kind === "claim" ? "App's claim" : r.kind}</span> },
    { id: "service", header: "Service", cell: (r) => r.service },
    { id: "org", header: "Organisation", cell: (r) => (r.tenant_id ? <span className="font-mono text-small">{r.tenant_id.slice(0, 8)}</span> : <span className="text-fg-muted">the app</span>) },
    { id: "result", header: "Result", cell: (r) => <Badge tone={r.result === "passed" || r.result === "verified" || r.result === "counted" ? "success" : r.state === "failed" || r.result === "failed" || r.result === "findings" || r.result === "rows_remain" ? "danger" : "neutral"}>{runResult(r)}</Badge> },
    {
      id: "counts",
      header: "Rows",
      className: "text-fg-muted",
      cell: (r) => (r.kind === "isolation" ? "—" : r.kind === "check" || r.kind === "vouch" ? checkSentence({ run_id: r.id, kind: r.kind, result: r.result ?? "", runner: r.runner, finished_at: r.finished_at, counted: r.counted, kept: r.kept, remaining: r.remaining, tables_with_rows: 0 } as DataCheck) : `${r.counted} counted`),
    },
    { id: "when", header: "When", className: "text-fg-muted", cell: (r) => (r.finished_at ? relative(r.finished_at) : relative(r.created_at)) },
  ];
  return (
    <Section title="Runs" label="Runs of the data checks" description="Counts, isolation checks, and what the app and operators said about deletions. Kept 90 days; isolation checks 400.">
      <InfiniteList
        query={list}
        items={(d) => d.pages.flatMap((p) => p.items)}
        skeleton={<TableSkeleton columns={cols.map((c) => c.header)} rows={2} />}
        renderError={(error, retry) => <ErrorState error={error} onRetry={retry} />}
        empty={<EmptyState icon={<Database />} title="No run yet">Runs appear when Matura counts an organisation's rows, checks isolation or an app claims a deletion.</EmptyState>}
      >
        {(rows) => (
          <DataTable
            label="Runs of the data checks"
            rows={rows}
            rowKey={(r) => r.id}
            columns={cols}
            actions={(r) => [{ label: "Report", onSelect: () => setOpen(r.id), disabled: r.state === "queued" || r.state === "running" }]}
            rowName={(r) => `${r.kind} of ${r.service}`}
          />
        )}
      </InfiniteList>
      <RunReport id={open} onClose={() => setOpen(null)} />
    </Section>
  );
}

/** The data lifecycle of one app: the level of separation, then the map, its login and its runs. */
export default function AppDataLifecycle({ slug }: { slug: string }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const data = useQuery({ queryKey: operatorKeys.appData(slug), queryFn: () => api.appData(slug) });
  const iso = useQuery({ queryKey: operatorKeys.appIsolation(slug), queryFn: () => api.appIsolation(slug) });
  const changed = () => {
    void qc.invalidateQueries({ queryKey: operatorKeys.appData(slug) });
    void qc.invalidateQueries({ queryKey: operatorKeys.appIsolation(slug) });
    void qc.invalidateQueries({ queryKey: operatorKeys.appRuns(slug) });
    void auditChanged(qc);
  };
  return (
    <>
      <Level slug={slug} />
      <Section
        title="Data map and database login"
        label="Data map and database login"
        description="What the app says it keeps of an organisation, who deletes it, and the read-only login Matura counts and checks with. The login is optional: without it Matura takes the app's word."
      >
        <QueryView query={data} rows={2}>
          {(d) =>
            d.declared ? (
              <div className="flex flex-col gap-3">
                {d.services.map((s) => (
                  <Service key={s.service} slug={slug} svc={s} hasRunning={!!iso.data?.services.find((x) => x.service === s.service)?.running} onChanged={changed} />
                ))}
              </div>
            ) : (
              <EmptyState icon={<ShieldCheck />} title="This app has not declared a data map">
                Matura cannot delete or check its data. The app's manifest says what it holds in its <span className="font-mono">data</span> block.
              </EmptyState>
            )
          }
        </QueryView>
      </Section>
      <Runs slug={slug} />
    </>
  );
}
