// SPDX-License-Identifier: Apache-2.0
// The person's own conversations in this organisation, a view of its own with its own header: search, open one, delete
// one or all.
import { useEffect, useRef, useState, type KeyboardEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowLeft, Ellipsis, MessagesSquare, Trash2, X } from "lucide-react";
import type { Conversation } from "./types";
import { useApp } from "../app/context";
import { errorText } from "../lib/errors";
import { ConfirmDialog } from "../ui/Dialog";
import { EmptyState } from "../ui/EmptyState";
import { IconButton } from "../ui/IconButton";
import { Input } from "../ui/Input";
import { Menu, MenuItem } from "../ui/Menu";
import { Skeleton } from "../ui/Spinner";
import { locale } from "../i18n";

const GROUPS = ["Today", "Earlier this week", "Older"] as const;

/** The group of a conversation last used at then: today, in the six days before, or longer ago. */
function groupOf(then: Date, now = new Date()): (typeof GROUPS)[number] {
  const start = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  if (then >= start) return "Today";
  start.setDate(start.getDate() - 6);
  return then >= start ? "Earlier this week" : "Older";
}

const day: Intl.DateTimeFormatOptions = { day: "numeric", month: "short" };
const WHEN: Record<(typeof GROUPS)[number], Intl.DateTimeFormatOptions> = { Today: { hour: "2-digit", minute: "2-digit" }, "Earlier this week": { weekday: "short" }, Older: day };

export function History({
  base,
  current,
  onBack,
  onClose,
  onOpen,
  onDeleted,
}: {
  base: string;
  /** The conversation that is open. */
  current: string;
  onBack: () => void;
  onClose: () => void;
  onOpen: (c: Conversation) => void;
  onDeleted: (id: string | "all") => void;
}) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const queryKey = ["assistant-conversations", base];
  const list = useQuery({
    queryKey,
    queryFn: () => ep.client.get<{ items: Conversation[] }>(`${base}/conversations`).then((r) => r.items),
    staleTime: 0,
    gcTime: 0,
  });
  const [search, setSearch] = useState("");
  const [deleting, setDeleting] = useState<Conversation | "all" | null>(null);
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState("");
  const field = useRef<HTMLInputElement>(null);
  useEffect(() => field.current?.focus(), []);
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
    field.current?.focus();
  };
  const name = (c: Conversation) => c.title || "Untitled conversation";
  const wanted = search.trim().toLowerCase();
  const found = (list.data ?? []).filter((c) => name(c).toLowerCase().includes(wanted)).sort((a, b) => b.updated_at.localeCompare(a.updated_at));
  // arrows move between the rows, from the search field down into them
  const move = (e: KeyboardEvent<HTMLDivElement>) => {
    const step = e.key === "ArrowDown" ? 1 : e.key === "ArrowUp" ? -1 : 0;
    if (!step) return;
    const rows = Array.from(e.currentTarget.querySelectorAll<HTMLElement>("[data-row]"));
    const at = rows.indexOf(document.activeElement as HTMLElement);
    if (at < 0 && document.activeElement !== field.current) return;
    e.preventDefault();
    const to = at + step;
    if (to < 0) field.current?.focus();
    else rows[Math.min(to, rows.length - 1)]?.focus();
  };
  return (
    <>
      <div className="flex h-12 shrink-0 items-center gap-1 border-b border-border px-3">
        <IconButton size="sm" placement="bottom" label="Back to the conversation" onClick={onBack}>
          <ArrowLeft aria-hidden className="size-4" />
        </IconButton>
        <h2 className="min-w-0 flex-1 truncate text-body font-semibold">Conversations</h2>
        <Menu
          align="end"
          trigger={({ open, toggle }) => (
            <IconButton size="sm" placement="bottom" label="More" aria-haspopup="menu" aria-expanded={open} onClick={toggle}>
              <Ellipsis aria-hidden className="size-4" />
            </IconButton>
          )}
        >
          {(close) => (
            <MenuItem
              danger
              disabled={!list.data?.length}
              icon={<Trash2 aria-hidden />}
              onSelect={() => {
                close();
                setDeleting("all");
              }}
            >
              Delete all
            </MenuItem>
          )}
        </Menu>
        <IconButton size="sm" placement="bottom" label="Close assistant" onClick={onClose}>
          <X aria-hidden className="size-4" />
        </IconButton>
      </div>
      <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-3" onKeyDown={move}>
        <Input ref={field} type="search" aria-label="Search conversations" placeholder="Search" value={search} onChange={(e) => setSearch(e.target.value)} className="shrink-0" />
        {failed ? <p className="text-small text-danger">{failed}</p> : null}
        {list.isPending ? (
          <div role="group" aria-busy="true" aria-label="Loading" className="flex flex-col gap-3">
            {[0, 1, 2].map((i) => (
              <div key={i} className="flex flex-col gap-1.5">
                <Skeleton className="h-3.5 w-2/3" />
                <Skeleton className="h-3 w-1/3" />
              </div>
            ))}
          </div>
        ) : list.isError ? (
          <p className="text-small text-danger">{errorText(list.error)}</p>
        ) : !list.data.length ? (
          <EmptyState icon={<MessagesSquare />} title="No conversations yet" />
        ) : !found.length ? (
          <p className="text-small text-fg-muted">No conversation matches.</p>
        ) : (
          GROUPS.map((group) => {
            const rows = found.filter((c) => groupOf(new Date(c.updated_at)) === group);
            if (!rows.length) return null;
            return (
              <section key={group} aria-label={group}>
                <h3 className="mb-1 text-caption font-medium text-fg-muted uppercase">{group}</h3>
                <ul className="flex flex-col">
                  {rows.map((c) => (
                    <li key={c.id} className="group flex items-center gap-1">
                      <button
                        type="button"
                        data-row
                        aria-current={c.id === current || undefined}
                        onClick={() => onOpen(c)}
                        className="min-w-0 flex-1 rounded-sm px-2 py-1.5 text-left hover:bg-bg-muted aria-current:bg-accent-subtle"
                      >
                        <span className="flex items-baseline gap-2">
                          <span className="min-w-0 flex-1 truncate text-body">{name(c)}</span>
                          <span className="shrink-0 text-caption text-fg-muted">{new Date(c.updated_at).toLocaleString(locale, WHEN[group])}</span>
                        </span>
                        <span className="block text-caption text-fg-muted">kept until {new Date(c.expires_at).toLocaleDateString(locale, day)}</span>
                      </button>
                      <IconButton
                        size="sm"
                        label={`Delete ${name(c)}`}
                        className="opacity-0 group-focus-within:opacity-100 group-hover:opacity-100 pointer-coarse:opacity-100"
                        onClick={() => setDeleting(c)}
                      >
                        <Trash2 aria-hidden className="size-3.5" />
                      </IconButton>
                    </li>
                  ))}
                </ul>
              </section>
            );
          })
        )}
      </div>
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
    </>
  );
}
