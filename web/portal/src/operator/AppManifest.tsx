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

function Preview({ result: r }: { result: ApplyResult }) {
  if (!r.changed) {
    return (
      <p role="status" className="text-[13px] text-fg">
        No changes: <span className="font-medium">{r.app.name}</span> already has this manifest.
      </p>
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
  const fail = (e: unknown) => setError(e instanceof ApiError && e.status === 422 ? sentence(e.detail) : errorText(e));
  const preview = useMutation({
    mutationFn: async (input: { text: string; slug: string; manifest: unknown }) => ({ ...input, result: await api.applyApp(input.slug, input.manifest, true) }),
    onSuccess: setChecked,
    onError: fail,
  });
  const apply = useMutation({
    mutationFn: (c: { slug: string; manifest: unknown }) => api.applyApp(c.slug, c.manifest, false),
    onSuccess: (r) => {
      toast.success(!r.changed ? "No changes" : r.created ? `${r.app.name} registered` : `${r.app.name} updated`);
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
          if (current.result.changed) apply.mutate(current);
          return;
        }
        const p = parse(text, app?.slug);
        if (typeof p === "string") return setError(p);
        preview.mutate({ text, ...p });
      }}
      footer={
        <>
          <Button onClick={onClose}>{current && !current.result.changed ? "Close" : "Cancel"}</Button>
          {current ? (
            <Button type="submit" variant="primary" loading={apply.isPending} disabled={!current.result.changed}>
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
