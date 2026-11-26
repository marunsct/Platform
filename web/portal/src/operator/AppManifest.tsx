// SPDX-License-Identifier: Apache-2.0
// Registering or updating an app from a pasted manifest: the server says what would change (a dry run), and what is
// applied is the text that was checked.
import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { keys } from "../app/queries";
import { errorText } from "../app/states";
import { ApiError } from "../lib/api";
import { sentence } from "../lib/errors";
import type { App } from "../lib/types";
import { Badge, Button, Dialog, Field, Table, Td, Textarea, Th, THead, Tr, useToast, type Tone } from "../ui";
import { operatorKeys, useOperatorApi, type ApplyResult } from "./api";
import { OnceDialog } from "./OnceDialog";

const tones: Record<string, Tone> = { added: "success", changed: "warning", removed: "danger", kept: "neutral" };

const shown = (v: unknown) => (v === undefined || v === null ? "—" : typeof v === "string" ? v : JSON.stringify(v));

/** The manifest and the app's address name, or why the text is not one. */
function parse(text: string, slug: string | undefined): { slug: string; manifest: unknown } | string {
  let m: unknown;
  try {
    m = JSON.parse(text);
  } catch (e) {
    return `This is not JSON: ${(e as Error).message}`;
  }
  if (typeof m !== "object" || m === null || Array.isArray(m)) return "A manifest is a JSON object.";
  const own = (m as { slug?: unknown }).slug;
  const name = slug ?? (typeof own === "string" ? own : "");
  if (!name) return 'Give the manifest a "slug": the address name of the app.';
  return { slug: name, manifest: m };
}

/** Whether applying would create or change the app's Keycloak client. */
const clientWork = (r: ApplyResult) => r.client?.state === "created" || r.client?.state === "updated";

/** Whether applying would do anything at all. */
const wouldDo = (r: ApplyResult) => r.changed || clientWork(r);

/** The client was not made what the manifest asks for, and applying was expected to. */
const clientProblem = (r: ApplyResult) => r.client?.state === "failed" || r.client?.state === "refused";

/** What applying does to the app's sign-in client in Keycloak; nothing to say when it is as it should be. */
function Client({ result: r }: { result: ApplyResult }) {
  const c = r.client;
  if (!c || c.state === "unchanged") return null;
  return (
    <section aria-label="Sign-in client" className="flex flex-col gap-2 text-[13px] text-fg-muted">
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
        <ul aria-label="Client settings" className="flex flex-col gap-1 font-mono text-xs break-words">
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

function Preview({ result: r }: { result: ApplyResult }) {
  if (!r.changed) {
    return (
      <div className="flex flex-col gap-3">
        <p role="status" className="text-[13px] text-fg">
          {clientWork(r) ? "No changes to the manifest of " : "No changes: "}
          <span className="font-medium">{r.app.name}</span>
          {clientWork(r) ? "." : " already has this manifest."}
        </p>
        <Client result={r} />
      </div>
    );
  }
  return (
    <section aria-label="What will change" className="flex flex-col gap-3">
      <p role="status" className="text-[13px] text-fg">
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
      <Table>
        <THead>
          <tr>
            <Th>Setting</Th>
            <Th>Change</Th>
            <Th>Before</Th>
            <Th>After</Th>
          </tr>
        </THead>
        <tbody>
          {r.changes.map((c) => (
            <Tr key={c.path + c.action}>
              <Td className="py-2 font-mono text-xs">{c.path}</Td>
              <Td>
                <Badge tone={tones[c.action]}>{c.action}</Badge>
              </Td>
              <Td className="max-w-48 py-2 font-mono text-xs break-words text-fg-muted">{shown(c.before)}</Td>
              <Td className="max-w-48 py-2 font-mono text-xs break-words">{shown(c.after)}</Td>
            </Tr>
          ))}
        </tbody>
      </Table>
      {r.roles.length ? (
        <ul aria-label="Roles" className="flex flex-col gap-1 text-[13px] text-fg-muted">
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
  const fail = (e: unknown) => setError(e instanceof ApiError && e.status === 422 ? sentence(e.detail) : errorText(e));
  const preview = useMutation({
    mutationFn: async (input: { text: string; slug: string; manifest: unknown }) => ({ ...input, result: await api.applyApp(input.slug, input.manifest, true) }),
    onSuccess: setChecked,
    onError: fail,
  });
  const apply = useMutation({
    mutationFn: (c: { slug: string; manifest: unknown }) => api.applyApp(c.slug, c.manifest, false),
    onSuccess: (r) => {
      toast.success(r.created ? `${r.app.name} registered` : r.changed ? `${r.app.name} updated` : clientWork(r) ? `Client ${r.client!.client_id} ${r.client!.state}` : "No changes");
      if (r.client?.secret || clientProblem(r)) return setDone(r);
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
      ]),
  });
  const current = checked && checked.text === text ? checked : null;
  if (done) {
    const finish = () => {
      onApplied(done);
      onClose();
    };
    if (done.client?.secret) {
      return (
        <OnceDialog
          secret={{
            title: "Client secret",
            label: "Client secret",
            value: done.client.secret,
            hint: `Of the client ${done.client.client_id} in Keycloak, which the app signs people in with. ${sentence(done.client.detail ?? "")}`,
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
        description="Its sign-in client is not as the manifest asks."
        footer={
          <Button variant="primary" onClick={finish}>
            Close
          </Button>
        }
      >
        <Client result={done} />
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
      className="w-[min(760px,calc(100vw-32px))]"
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
      <div className="flex max-h-[60vh] flex-col gap-4 overflow-y-auto">
        <Field label="Manifest">
          {(id) => (
            <Textarea
              id={id}
              autoFocus
              rows={current ? 6 : 14}
              spellCheck={false}
              className="shrink-0 font-mono text-xs"
              placeholder={'{\n  "slug": "notes",\n  "name": "Notes",\n  …\n}'}
              value={text}
              onChange={(e) => {
                setText(e.target.value);
                setError("");
              }}
            />
          )}
        </Field>
        {error ? (
          <p role="alert" className="text-xs text-danger">
            {error}
          </p>
        ) : null}
        {current ? <Preview result={current.result} /> : null}
      </div>
    </Dialog>
  );
}

/** The dialog is mounted only while open, so each opening starts empty. */
export function ManifestDialog({ open, ...rest }: { open: boolean; app?: App; onClose: () => void; onApplied: (r: ApplyResult) => void }) {
  return open ? <Form {...rest} /> : null;
}
