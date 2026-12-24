// SPDX-License-Identifier: Apache-2.0
// Registering or updating an app from a pasted manifest: the server says what would change (a dry run), and what is
// applied is the text that was checked.
import { useRef, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { FileUp } from "lucide-react";
import { keys } from "../app/queries";
import { errorText } from "../app/states";
import { ApiError } from "../lib/api";
import { sentence } from "../lib/errors";
import { DOOR_ONLY, profileWords } from "../lib/integration";
import type { App } from "../lib/types";
import { Badge, Button, DataTable, Dialog, Field, InlineAlert, OnceDialog, Textarea, useToast, type Tone } from "../ui";
import { auditChanged, operatorKeys, useOperatorApi, type ApplyResult } from "./api";
import { whereJsonFails } from "./json";

const tones: Record<string, Tone> = { added: "success", changed: "warning", removed: "danger", kept: "neutral" };

const shown = (v: unknown) => (v === undefined || v === null ? "—" : typeof v === "string" ? v : JSON.stringify(v));

/** The manifest and the app's address name, or why the text is not one. */
function parse(text: string, slug: string | undefined): { slug: string; manifest: unknown } | string {
  let m: unknown;
  try {
    m = JSON.parse(text);
  } catch (e) {
    const at = whereJsonFails(text);
    return `This is not JSON${at ? ` (line ${at.line}, column ${at.column})` : ""}: ${(e as Error).message}`;
  }
  if (typeof m !== "object" || m === null || Array.isArray(m)) return "A manifest is a JSON object.";
  const own = (m as { slug?: unknown }).slug;
  const name = slug ?? (typeof own === "string" ? own : "");
  if (!name) return 'Give the manifest a "slug": the address name of the app.';
  return { slug: name, manifest: m };
}

/** Whether applying would create or change the app's Keycloak client. */
const clientWork = (r: ApplyResult) => r.client?.state === "created" || r.client?.state === "updated";

/** Whether applying would make or change the app's webhook endpoint. */
const hookWork = (r: ApplyResult) => r.webhook?.state === "created" || r.webhook?.state === "updated";

/** Whether applying would do anything at all. */
const wouldDo = (r: ApplyResult) => r.changed || clientWork(r) || hookWork(r);

/** The webhook endpoint was not made what the manifest asks for. */
const hookProblem = (r: ApplyResult) => r.webhook?.state === "failed";

/** The client was not made what the manifest asks for, and applying was expected to. */
const clientProblem = (r: ApplyResult) => r.client?.state === "failed" || r.client?.state === "refused";

/** What applying does to the app's sign-in client in Keycloak; nothing to say when it is as it should be. */
function Client({ result: r }: { result: ApplyResult }) {
  const c = r.client;
  if (!c || c.state === "unchanged") return null;
  return (
    <section aria-label="Sign-in client" className="flex flex-col gap-2 text-body text-fg-muted">
      <p>
        {clientWork(r) ? (
          <>
            Its client <span className="font-mono text-fg">{c.client_id}</span> will be {c.state} in Keycloak.
            {c.state === "created" && r.app.manifest.auth && !r.app.manifest.auth.public_client ? " Its secret is shown once, after you apply." : ""}
          </>
        ) : (
          <>
            <Badge tone={c.state === "failed" || c.state === "refused" ? "danger" : "neutral"}>{c.state === "not-configured" ? "not managed" : c.state}</Badge>{" "}
            Client <span className="font-mono text-fg">{c.client_id}</span>: {sentence(c.detail ?? "left as it is")}
          </>
        )}
      </p>
      {c.state === "updated" ? (
        <ul aria-label="Client settings" className="flex flex-col gap-1 font-mono text-small break-words">
          {c.changes.map((x) => (
            <li key={x.path}>
              {x.path}: {shown(x.before)} → <span className="text-fg">{shown(x.after)}</span>
            </li>
          ))}
        </ul>
      ) : null}
    </section>
  );
}

/** How the app says it joins Matura, in words, and that a change of it changes what people are told. */
function IntegrationLine({ result: r }: { result: ApplyResult }) {
  const profile = r.app.manifest.integration?.profile;
  const changed = r.changes.some((c) => c.effect === "integration");
  if (!profile && !changed) return null;
  const words = profile ? profileWords[profile] : undefined;
  return (
    <section aria-label="How this app joins Matura" className="flex flex-col gap-1 text-body text-fg-muted">
      <h3 className="text-small font-medium text-fg">How this app joins Matura</h3>
      {words ? (
        <p>
          <span className="font-medium text-fg">{words.label}.</span> {words.line}
          {words.doorOnly ? <> {DOOR_ONLY}</> : null}
        </p>
      ) : (
        <p>The app no longer declares how it joins Matura.</p>
      )}
      {changed ? (
        <p>
          <Badge tone="warning">changes what people are told</Badge> Organisations see this wording on the app's data page. It does not change the isolation level, which rests on evidence.
        </p>
      ) : null}
    </section>
  );
}

/** Changes of the claims the app's tokens carry under its own names, and of its back-channel logout address (P5). */
function ClaimsLine({ result: r }: { result: ApplyResult }) {
  const list = r.changes.filter((c) => c.effect === "claims" || c.effect === "logout");
  if (!list.length) return null;
  return (
    <section aria-label="Token claims and sign-out" className="flex flex-col gap-1 text-body text-fg-muted">
      <h3 className="text-small font-medium text-fg">Token claims and sign-out</h3>
      <ul className="flex flex-col gap-1 font-mono text-small break-words">
        {list.map((x) => (
          <li key={x.path}>
            {x.path}: {shown(x.before)} → <span className="text-fg">{shown(x.after)}</span>
          </li>
        ))}
      </ul>
    </section>
  );
}

/** What applying does to the app's webhook endpoint (events.webhook_url). */
function Hook({ result: r }: { result: ApplyResult }) {
  const h = r.webhook;
  if (!h || h.state === "unchanged") return null;
  return (
    <section aria-label="Webhook endpoint" className="flex flex-col gap-1 text-body text-fg-muted">
      <h3 className="text-small font-medium text-fg">Webhook endpoint</h3>
      {h.state === "created" ? (
        <p>
          Applying makes a webhook endpoint at <span className="font-mono text-fg break-all">{h.url}</span>. Its signing secret is shown once, after you apply: have a place ready to keep it.
        </p>
      ) : h.state === "updated" ? (
        <p>
          Applying changes the address of the app's endpoint from <span className="font-mono text-fg break-all">{h.previous_url}</span> to <span className="font-mono text-fg break-all">{h.url}</span>. Its signing secret stays.
        </p>
      ) : (
        <p>
          <Badge tone={h.state === "failed" ? "danger" : "neutral"}>{h.state}</Badge> {sentence(h.detail ?? "")}
        </p>
      )}
    </section>
  );
}

/** What the app says it holds in its own databases, and who deletes it (ADR 0012 §3): read-only. */
function DataLine({ result: r }: { result: ApplyResult }) {
  const d = r.app.manifest.data;
  const deletion = r.changes.filter((c) => c.effect === "deletion" || c.effect === "erasure");
  if (!d && !deletion.length) return null;
  const by = (b?: string) => (b === "matura" ? "Matura deletes them" : b === "agent" ? "Matura's agent beside the app deletes them" : "the app deletes them itself");
  return (
    <section aria-label="What this app holds" className="flex flex-col gap-1 text-body text-fg-muted">
      <h3 className="text-small font-medium text-fg">What this app holds and who deletes it</h3>
      {d ? (
        <ul className="flex flex-col gap-0.5">
          {Object.entries(d.services).map(([name, m]) => (
            <li key={name}>
              <span className="font-mono text-fg">{name}</span>: {m.tables?.length ?? 0} tables; {by(m.delete?.by)}.
            </li>
          ))}
          {d.outside?.length ? <li>{d.outside.length} thing{d.outside.length === 1 ? "" : "s"} it holds outside, which Matura does not delete.</li> : null}
        </ul>
      ) : (
        <p>The app no longer declares what it holds.</p>
      )}
      {deletion.length ? (
        <p>
          <Badge tone="warning">changes what Matura deletes or checks</Badge> An operator approves a changed map again before Matura deletes or exports by it.
        </p>
      ) : null}
    </section>
  );
}

function Preview({ result: r }: { result: ApplyResult }) {
  if (!r.changed) {
    return (
      <div className="flex flex-col gap-3">
        <p role="status" className="text-body text-fg">
          {clientWork(r) || hookWork(r) ? "No changes to the manifest of " : "No changes: "}
          <span className="font-medium">{r.app.name}</span>
          {clientWork(r) || hookWork(r) ? "." : " already has this manifest."}
        </p>
        <DataLine result={r} />
        <IntegrationLine result={r} />
        <ClaimsLine result={r} />
        <Hook result={r} />
        <Client result={r} />
      </div>
    );
  }
  return (
    <section aria-label="What will change" className="flex flex-col gap-3">
      <p role="status" className="text-body text-fg">
        {r.created ? (
          <>
            This registers <span className="font-medium">{r.app.name}</span> as a new app.
          </>
        ) : (
          <>
            This updates <span className="font-medium">{r.app.name}</span> in every organisation using it.
          </>
        )}
      </p>
      <DataTable
        label="Changes"
        rows={r.changes}
        rowKey={(c) => c.path + c.action}
        columns={[
          { id: "setting", header: "Setting", priority: 1, className: "py-2 font-mono text-small break-all", cell: (c) => c.path },
          { id: "change", header: "Change", cell: (c) => <Badge tone={tones[c.action]}>{c.action}</Badge> },
          { id: "before", header: "Before", className: "sm:max-w-48 py-2 font-mono text-small break-all text-fg-muted", cell: (c) => shown(c.before) },
          { id: "after", header: "After", className: "sm:max-w-48 py-2 font-mono text-small break-all", cell: (c) => shown(c.after) },
        ]}
      />
      {r.roles.length ? (
        <ul aria-label="Roles" className="flex flex-col gap-1 text-body text-fg-muted">
          {r.roles.map((role) => (
            <li key={role.name} className="flex flex-wrap items-center gap-2">
              <Badge tone={tones[role.action]}>{role.action}</Badge>
              <span>
                role <span className="font-medium text-fg">{role.name}</span>
                {role.action === "kept" ? " (edited in Matura, so the manifest leaves it as it is)" : `: ${role.permissions.join(", ") || "no permissions"}`}
              </span>
            </li>
          ))}
        </ul>
      ) : null}
      <DataLine result={r} />
      <IntegrationLine result={r} />
      <ClaimsLine result={r} />
      <Hook result={r} />
      <Client result={r} />
    </section>
  );
}

function Form({ app, onClose, onApplied }: { app?: App; onClose: () => void; onApplied: (r: ApplyResult) => void }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [text, setText] = useState("");
  // the text the preview is of; editing it makes the preview stale
  const [checked, setChecked] = useState<{ text: string; slug: string; manifest: unknown; result: ApplyResult } | null>(null);
  const [error, setError] = useState("");
  // applied, with something left to tell: a secret shown once, or a client that is not as the manifest asks
  const [done, setDone] = useState<ApplyResult | null>(null);
  // the client's secret was shown and closed; the webhook's comes next
  const [clientSecretSeen, setClientSecretSeen] = useState(false);
  const fail = (e: unknown) => setError(e instanceof ApiError && e.status === 422 ? sentence(e.detail) : errorText(e));
  const preview = useMutation({
    mutationFn: async (input: { text: string; slug: string; manifest: unknown }) => ({ ...input, result: await api.applyApp(input.slug, input.manifest, true) }),
    onSuccess: setChecked,
    onError: fail,
  });
  const apply = useMutation({
    mutationFn: (c: { slug: string; manifest: unknown }) => api.applyApp(c.slug, c.manifest, false),
    onSuccess: (r) => {
      toast.success(r.created ? `${r.app.name} registered` : r.changed ? `${r.app.name} updated` : clientWork(r) ? `Client ${r.client!.client_id} ${r.client!.state}` : hookWork(r) ? `Webhook ${r.webhook!.state}` : "No changes");
      if (r.client?.secret || r.webhook?.secret || clientProblem(r) || hookProblem(r)) return setDone(r);
      onApplied(r);
      onClose();
    },
    onError: (e) => {
      setChecked(null);
      fail(e);
    },
    onSettled: (_r, _e, c) =>
      Promise.all([
        qc.invalidateQueries({ queryKey: keys.apps }),
        qc.invalidateQueries({ queryKey: keys.roles(c.slug) }),
        qc.invalidateQueries({ queryKey: operatorKeys.stats }),
        auditChanged(qc),
      ]),
  });
  const file = useRef<HTMLInputElement>(null);
  const edit = (to: string) => {
    setText(to);
    setError("");
  };
  const load = (f: File | undefined) => {
    if (f) void f.text().then(edit, () => setError("Couldn't read the file."));
  };
  const current = checked && checked.text === text ? checked : null;
  if (done) {
    const finish = () => {
      onApplied(done);
      onClose();
    };
    const hookSecret = done.webhook?.secret;
    if (done.client?.secret && !clientSecretSeen) {
      return (
        <OnceDialog
          secret={{
            title: "Client secret",
            label: "Client secret",
            value: done.client.secret,
            hint: `Of the client ${done.client.client_id} in Keycloak, which the app signs people in with. ${sentence(done.client.detail ?? "")}`,
            also: [{ label: "Client id", value: done.client.client_id }],
          }}
          onClose={() => (hookSecret ? setClientSecretSeen(true) : finish())}
        />
      );
    }
    if (hookSecret) {
      return (
        <OnceDialog
          secret={{
            title: "Webhook signing secret",
            label: "Signing secret",
            value: hookSecret,
            hint: `Of the webhook endpoint at ${done.webhook!.url}. The app's receiver verifies each delivery with it (MATURA_WEBHOOK_SECRET in the SDKs). To replace it later, rotate it under Webhooks of the app.`,
            also: [{ label: "Address", value: done.webhook!.url ?? "" }],
          }}
          onClose={finish}
        />
      );
    }
    return (
      <Dialog
        open
        onClose={finish}
        title={`${done.app.name}: the manifest is stored`}
        description={clientProblem(done) ? "Its sign-in client is not as the manifest asks." : "Its webhook endpoint is not as the manifest asks."}
        footer={
          <Button variant="primary" onClick={finish}>
            Close
          </Button>
        }
      >
        <Client result={done} />
        <Hook result={done} />
      </Dialog>
    );
  }
  return (
    <Dialog
      open
      onClose={onClose}
      backdropClose={false}
      title={app ? `Update ${app.name}` : "Register an app"}
      description="Paste the app's manifest as JSON. Nothing is stored until you have seen what changes and applied it."
      size="lg"
      onSubmit={() => {
        setError("");
        if (current) {
          if (wouldDo(current.result)) apply.mutate(current);
          return;
        }
        const p = parse(text, app?.slug);
        if (typeof p === "string") return setError(p);
        preview.mutate({ text, ...p });
      }}
      footer={
        <>
          <Button onClick={onClose}>{current && !wouldDo(current.result) ? "Close" : "Cancel"}</Button>
          {current ? (
            <Button type="submit" variant="primary" loading={apply.isPending} disabled={!wouldDo(current.result)}>
              {current.result.created ? "Register" : "Apply changes"}
            </Button>
          ) : (
            <Button type="submit" variant="primary" loading={preview.isPending} disabled={!text.trim()}>
              Preview changes
            </Button>
          )}
        </>
      }
    >
      {/* a file dropped here is read into the text, which stays what is checked and applied */}
      <div
        className="flex flex-col gap-2"
        onDragOver={(e) => e.preventDefault()}
        onDrop={(e) => {
          if (!e.dataTransfer.files.length) return;
          e.preventDefault();
          load(e.dataTransfer.files[0]);
        }}
      >
        <Field label="Manifest">
          {(id) => (
            <Textarea
              id={id}
              autoFocus
              rows={current ? 6 : 14}
              spellCheck={false}
              className="font-mono text-small"
              placeholder={'{\n  "slug": "notes",\n  "name": "Notes",\n  …\n}'}
              value={text}
              onChange={(e) => edit(e.target.value)}
            />
          )}
        </Field>
        <div className="flex flex-wrap items-center gap-2 text-small text-fg-muted">
          <Button size="sm" icon={<FileUp aria-hidden className="size-3.5" />} onClick={() => file.current?.click()}>
            Choose a JSON file
          </Button>
          or drop one on the text.
          {app && !text ? (
            <Button size="sm" onClick={() => edit(JSON.stringify(app.manifest, null, 2))}>
              Start from the stored manifest
            </Button>
          ) : null}
          <input
            ref={file}
            type="file"
            accept=".json,application/json"
            hidden
            data-manifest-file=""
            onChange={(e) => {
              load(e.target.files?.[0]);
              e.target.value = ""; // the same file chosen again is read again
            }}
          />
        </div>
      </div>
      {error ? (
        <InlineAlert tone="danger" role="alert">
          {error}
        </InlineAlert>
      ) : null}
      {current ? <Preview result={current.result} /> : null}
    </Dialog>
  );
}

/** The dialog is mounted only while open, so each opening starts empty. */
export function ManifestDialog({ open, ...rest }: { open: boolean; app?: App; onClose: () => void; onApplied: (r: ApplyResult) => void }) {
  return open ? <Form {...rest} /> : null;
}
