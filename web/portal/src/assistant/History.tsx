// SPDX-License-Identifier: Apache-2.0
// The person's own conversations in this organisation: open one, delete one or all.
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Trash2 } from "lucide-react";
import type { Conversation } from "./types";
import { useApp } from "../app/context";
import { errorText } from "../lib/errors";
import { Button } from "../ui/Button";
import { ConfirmDialog } from "../ui/Dialog";
import { IconButton } from "../ui/IconButton";

export function History({ base, onOpen, onDeleted }: { base: string; onOpen: (c: Conversation) => void; onDeleted: (id: string | "all") => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const queryKey = ["assistant-conversations", base];
  const list = useQuery({
    queryKey,
    queryFn: () => ep.client.get<{ items: Conversation[] }>(`${base}/conversations`).then((r) => r.items),
    staleTime: 0,
    gcTime: 0,
  });
  const [deleting, setDeleting] = useState<Conversation | "all" | null>(null);
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState("");
  const remove = async () => {
    const what = deleting!;
    setBusy(true);
    setFailed("");
    try {
      await ep.client.del(what === "all" ? `${base}/conversations` : `${base}/conversations/${encodeURIComponent(what.id)}`);
      onDeleted(what === "all" ? "all" : what.id);
    } catch (e) {
      setFailed(`Couldn't delete. ${errorText(e)}`);
    }
    setBusy(false);
    setDeleting(null);
    void qc.invalidateQueries({ queryKey });
  };
  const name = (c: Conversation) => c.title || "Untitled conversation";
  return (
    <div className="min-h-0 flex-1 overflow-y-auto p-3">
      <h3 className="mb-2 text-body font-semibold">Your conversations</h3>
      {failed ? <p className="mb-2 text-small text-danger">{failed}</p> : null}
      {list.isPending ? (
        <p className="text-small text-fg-muted">Loading…</p>
      ) : list.isError ? (
        <p className="text-small text-danger">{errorText(list.error)}</p>
      ) : !list.data.length ? (
        <p className="text-small text-fg-muted">None yet.</p>
      ) : (
        <>
          <ul className="flex flex-col divide-y divide-border">
            {list.data.map((c) => (
              <li key={c.id} className="flex items-center gap-1">
                <button type="button" onClick={() => onOpen(c)} className="min-w-0 flex-1 rounded-sm px-1 py-2 text-left hover:bg-bg-muted">
                  <span className="block truncate text-body">{name(c)}</span>
                  <span className="block text-caption text-fg-muted">{new Date(c.updated_at).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" })}</span>
                </button>
                <IconButton size="sm" tooltip={false} label={`Delete ${name(c)}`} onClick={() => setDeleting(c)}>
                  <Trash2 aria-hidden className="size-3.5" />
                </IconButton>
              </li>
            ))}
          </ul>
          <Button size="sm" variant="danger-ghost" className="mt-3" onClick={() => setDeleting("all")}>
            Delete all
          </Button>
        </>
      )}
      <ConfirmDialog
        open={deleting !== null}
        onClose={() => setDeleting(null)}
        onConfirm={() => void remove()}
        title={deleting === "all" ? "Delete all conversations?" : "Delete this conversation?"}
        description="Its messages and suggestions are removed for good. Changes you confirmed stay."
        confirmLabel="Delete"
        danger
        loading={busy}
      />
    </div>
  );
}
