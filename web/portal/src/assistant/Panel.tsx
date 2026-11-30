// SPDX-License-Identifier: Apache-2.0
// The assistant (docs/review/2026-11-29-assistant.md §12.3): docked beside the page on a wide window, a sheet over it
// on a narrower one, the whole screen on a phone. A chunk of its own, fetched when somebody opens it.
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { Link, useRouter, useRouterState } from "@tanstack/react-router";
import { ExternalLink, History as HistoryIcon, Info, Send, Square, SquarePen, X } from "lucide-react";
import { ActionCard } from "./ActionCard";
import { useChat, type Item } from "./chat";
import { History } from "./History";
import { portalPath, webAddress } from "./links";
import { Markdown, type LinkTo } from "./Markdown";
import { suggestionsFor } from "./suggestions";
import type { Handoff } from "./types";
import type { Availability } from "../app/assistant";
import type { PanelRequest } from "../app/AssistantGate";
import { pagePath } from "../app/nav";
import { useCurrentTenant } from "../app/queries";
import { useOrganisationName } from "../app/Rail";
import { Seal } from "../ui/Avatar";
import { Button } from "../ui/Button";
import { Drawer } from "../ui/Drawer";
import { IconButton } from "../ui/IconButton";
import { Textarea } from "../ui/Input";
import { OnceDialog, type Once } from "../ui/OnceDialog";

const WIDE = "(min-width: 1280px)";
const media = () => (typeof matchMedia === "function" ? matchMedia(WIDE) : undefined);
const useWide = () =>
  useSyncExternalStore(
    (changed) => {
      const m = media();
      m?.addEventListener("change", changed);
      return () => m?.removeEventListener("change", changed);
    },
    () => !!media()?.matches,
  );

// a reminder before sending; the server checks again, and more thoroughly
const SECRET = /-----BEGIN [A-Z ]*PRIVATE KEY|\beyJ[\w-]{8,}\.[\w-]{8,}\.[\w-]{8,}|\bsk-[\w-]{20,}/;

const seenKey = (tid: string) => `matura.portal.assistant.seen.${tid}`;
function wasSeen(tid: string) {
  try {
    return localStorage.getItem(seenKey(tid)) === "1";
  } catch {
    return false;
  }
}
function remember(tid: string) {
  try {
    localStorage.setItem(seenKey(tid), "1");
  } catch {
    // private window: said again next time
  }
}

export default function Panel({ tid, status, request, onClose }: { tid: string; status: Availability | undefined; request: PanelRequest; onClose: () => void }) {
  const wide = useWide();
  const router = useRouter();
  const [secrets, setSecrets] = useState<Once[]>([]);
  const chat = useChat(tid, useCallback((s: Once) => setSecrets((q) => [...q, s]), []));
  // held here, so that closing the sheet loses nothing
  const [draft, setDraft] = useState(request.draft);
  const [history, setHistory] = useState(false);
  const [about, setAbout] = useState(() => !wasSeen(tid));
  const [warned, setWarned] = useState(false);
  const [asked, setAsked] = useState(request.n);
  if (asked !== request.n) {
    setAsked(request.n);
    if (request.draft) {
      setDraft(request.draft);
      setHistory(false);
    }
  }
  const name = useOrganisationName() ?? "Organisation";
  const { canManage } = useCurrentTenant();
  // where the person is: a hint for the model, which grants nothing
  const where = useRouterState({
    select: (s) => {
      const match = s.matches.at(-1);
      const search = s.location.search as { member?: unknown; open?: unknown };
      const record = search.member ?? search.open;
      return `${pagePath(match?.routeId ?? "/")}\n${typeof record === "string" ? record.slice(0, 100) : ""}`;
    },
  });
  const [page = "", record] = where.split("\n");

  const input = useRef<HTMLTextAreaElement>(null);
  useEffect(() => {
    if (request.open && !history) input.current?.focus();
  }, [request.open, request.n, history, wide]);
  const log = useRef<HTMLDivElement>(null);
  const follow = useRef(true);
  useLayoutEffect(() => {
    if (follow.current && log.current) log.current.scrollTop = log.current.scrollHeight;
  }, [chat.items, chat.activity, request.open]);

  const say = async (text: string) => {
    follow.current = true;
    if (!(await chat.send(text, { page, record: record || undefined }))) setDraft((now) => now || text);
  };
  const submit = () => {
    const text = draft.trim();
    if (!text || chat.streaming) return;
    if (SECRET.test(text)) return setWarned(true);
    setDraft("");
    void say(text);
  };

  /** Follows a link to a portal page; the sheet gets out of the way. */
  const go = (path: string, search?: object) => {
    if (!wide) onClose();
    void router.navigate({ to: path, search } as never);
  };
  const cited = new Set(chat.items.flatMap((i) => (i.kind === "answer" ? i.citations.map((c) => c.url) : [])));
  const link: LinkTo = (href, children) => {
    const path = portalPath(href, tid);
    if (path) {
      return (
        <Link
          to={path as "/"}
          onClick={(e) => {
            if (e.button || e.metaKey || e.ctrlKey || e.shiftKey) return;
            if (!wide) onClose();
          }}
          className="text-accent-text underline"
        >
          {children}
        </Link>
      );
    }
    return cited.has(href) && webAddress(href) ? (
      <a href={href} target="_blank" rel="noopener noreferrer" className="text-accent-text underline">
        {children}
      </a>
    ) : null;
  };

  const handoff = (h: Handoff): ReactNode => {
    const fields = Object.entries(h.fields ?? {});
    // a page address with something left to fill in leads to the list above it
    const path = h.kind === "page" ? portalPath((h.page ?? "").replace(/\/\$.*$/, ""), tid) : null;
    return (
      <div className="flex flex-col items-start gap-1.5">
        {path ? (
          <Button size="sm" onClick={() => go(path, path.endsWith("/invitations") ? { invite: true } : undefined)}>
            Open {h.label}
          </Button>
        ) : h.kind === "app" && webAddress(h.url) ? (
          <a href={h.url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-accent-text underline">
            {h.label}
            <ExternalLink aria-hidden className="size-3.5" />
          </a>
        ) : null}
        {fields.length ? (
          <dl className="text-small text-fg-muted">
            <p>To enter there:</p>
            {fields.map(([k, v]) => (
              <div key={k} className="flex flex-wrap gap-x-1.5 break-all">
                <dt className="font-medium">{k}</dt>
                <dd>{v}</dd>
              </div>
            ))}
          </dl>
        ) : null}
      </div>
    );
  };

  const lastUser = chat.items.reduce((at, i, n) => (i.kind === "user" ? n : at), -1);
  /** The changes of one answer that may be confirmed with one press, listed after the last of them. */
  const batch = (item: Item): ReactNode => {
    if (item.kind !== "action") return null;
    const open = chat.items.filter(
      (i): i is Extract<Item, { kind: "action" }> =>
        i.kind === "action" && i.action.turn_seq === item.action.turn_seq && i.action.class === "change" && i.action.state === "proposed" && Date.parse(i.action.expires_at) > Date.now(),
    );
    if (open.length < 2 || open.at(-1) !== item) return null;
    const some = open.slice(0, 10);
    const ids = some.map((i) => i.action.id);
    return (
      <div className="flex flex-col items-start gap-1.5 rounded-md border border-border-strong p-3">
        <ul aria-label="Changes confirmed together" className="list-disc pl-5 text-small">
          {some.map((i) => (
            <li key={i.key} className="break-words">
              {i.action.card.title}
            </li>
          ))}
        </ul>
        <Button size="sm" variant="primary" loading={ids.some((id) => chat.confirming.includes(id))} onClick={() => void chat.confirmAll(ids)}>
          Confirm all {some.length} changes
        </Button>
      </div>
    );
  };

  const row = (item: Item, n: number): ReactNode => {
    switch (item.kind) {
      case "user":
        return (
          <p className="ml-8 self-end rounded-md bg-accent-subtle px-3 py-2 break-words whitespace-pre-wrap">
            <span className="sr-only">You: </span>
            {item.text}
          </p>
        );
      case "answer": {
        return (
          <div className="flex flex-col gap-2">
            <span className="sr-only">Assistant: </span>
            <Markdown text={item.text} link={link} />
            {item.citations.length ? (
              <ul aria-label="Sources" className="flex flex-wrap gap-1.5">
                {item.citations.map((c) => (
                  <li key={c.id} className="rounded-full border border-border bg-bg-subtle px-2 py-0.5 text-caption">
                    {webAddress(c.url) ? (
                      <a href={c.url} target="_blank" rel="noopener noreferrer" className="text-accent-text hover:underline">
                        {c.title}
                      </a>
                    ) : (
                      c.title
                    )}
                  </li>
                ))}
              </ul>
            ) : null}
          </div>
        );
      }
      case "ask":
        return (
          <div className="flex flex-col gap-2">
            <p className="break-words">{item.question}</p>
            {item.choices.length && n > lastUser ? (
              <div role="group" aria-label="Choices" className="flex flex-wrap gap-1.5">
                {item.choices.map((c) => (
                  <Button key={c} size="sm" disabled={chat.streaming} onClick={() => void say(c)} className="h-auto! min-h-(--control-h-sm) text-left whitespace-normal!">
                    {c}
                  </Button>
                ))}
              </div>
            ) : null}
          </div>
        );
      case "action":
        return (
          <ActionCard
            item={item}
            busy={chat.confirming.includes(item.action.id)}
            onConfirm={(typed) => void chat.confirm(item.action.id, typed)}
            onCancel={() => void chat.cancel(item.action.id)}
            onAskAgain={() => void say(`The record changed. Please propose this again: ${item.action.card.title}`.slice(0, status?.max_message_chars))}
          />
        );
      case "handoff":
        return handoff(item.handoff);
      case "notice":
        return (
          <div className="flex flex-col items-start gap-1.5 rounded-sm bg-bg-muted px-3 py-2 text-small">
            <p className="break-words">{item.text}</p>
            {item.next ? (
              <Button size="sm" onClick={item.next === "check" ? chat.check : chat.fresh}>
                {item.next === "check" ? "Check again" : "Start a new conversation"}
              </Button>
            ) : null}
          </div>
        );
    }
  };

  const left = status?.turns_left_today ?? 0;
  const off = status && !status.enabled;
  const view = (
    <div
      className="flex min-h-0 flex-1 flex-col text-body"
      onKeyDown={(e) => {
        if (wide && e.key === "Escape" && !e.defaultPrevented) onClose();
      }}
    >
      <div className="flex h-12 shrink-0 items-center gap-1 border-b border-border px-3">
        <Seal name={name} id={tid} size="sm" />
        <div className="min-w-0 flex-1 leading-tight">
          <h2 className="text-body font-semibold">Assistant</h2>
          <p className="truncate text-caption text-fg-muted">{name}</p>
        </div>
        <IconButton size="sm" tooltip={false} label="About the model" aria-expanded={about} onClick={() => setAbout(!about)}>
          <Info aria-hidden className="size-4" />
        </IconButton>
        <IconButton
          size="sm"
          tooltip={false}
          label="New conversation"
          onClick={() => {
            chat.fresh();
            setHistory(false);
          }}
        >
          <SquarePen aria-hidden className="size-4" />
        </IconButton>
        <IconButton size="sm" tooltip={false} label="History" aria-pressed={history} onClick={() => setHistory(!history)}>
          <HistoryIcon aria-hidden className="size-4" />
        </IconButton>
        <IconButton size="sm" tooltip={false} label="Close assistant" onClick={onClose}>
          <X aria-hidden className="size-4" />
        </IconButton>
      </div>
      {about ? (
        <div className="shrink-0 border-b border-border bg-bg-subtle px-3 py-2 text-small">
          {status?.label ? <p className="font-medium break-words">{status.label}</p> : null}
          <p className="text-fg-muted">
            What you type, and what the assistant reads to answer (names, email addresses and roles can be among it), is sent to that model. Secrets are removed. Your conversations are visible to
            you only, and you can delete them under History.
          </p>
          <Button
            size="sm"
            className="mt-1.5"
            onClick={() => {
              remember(tid);
              setAbout(false);
              input.current?.focus();
            }}
          >
            Got it
          </Button>
        </div>
      ) : null}
      {history ? (
        <History
          base={chat.base}
          onOpen={(c) => {
            setHistory(false);
            follow.current = true;
            void chat.open(c);
          }}
          onDeleted={(id) => {
            if (id === "all" || id === chat.current()) chat.fresh();
          }}
        />
      ) : (
        <div
          ref={log}
          role="log"
          aria-label="Conversation"
          aria-busy={chat.streaming}
          tabIndex={0}
          onScroll={(e) => {
            const t = e.currentTarget;
            follow.current = t.scrollHeight - t.scrollTop - t.clientHeight < 40;
          }}
          className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-3"
        >
          {!chat.items.length ? (
            <div className="flex flex-col items-start gap-2">
              <p className="font-medium">What do you need?</p>
              {suggestionsFor(page, canManage, status?.level).map((s) => (
                <Button key={s} size="sm" disabled={off} onClick={() => void say(s)} className="h-auto! min-h-(--control-h-sm) py-1 text-left whitespace-normal!">
                  {s}
                </Button>
              ))}
            </div>
          ) : null}
          {chat.items.map((item, n) => (
            <div key={item.key} className="flex flex-col gap-3">
              {row(item, n)}
              {batch(item)}
            </div>
          ))}
          {chat.streaming ? <p className="text-small text-fg-muted">{chat.activity ? `${chat.activity}…` : "Answering…"}</p> : null}
        </div>
      )}
      <form
        className="flex shrink-0 flex-col gap-1.5 border-t border-border p-3"
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
      >
        {off ? <p className="text-small text-fg-muted">The assistant is not available here at the moment.</p> : null}
        {warned ? <p className="text-small text-danger">This looks like a key or token. Remove it: secrets are entered in the portal's own forms, never here.</p> : null}
        {!off && status && left <= 10 ? <p className="text-caption text-fg-muted">{left ? `${left} message${left === 1 ? "" : "s"} left today.` : "You have reached today's limit of messages."}</p> : null}
        <div className="flex items-end gap-2">
          <Textarea
            ref={input}
            aria-label="Message to the assistant"
            placeholder="Ask a question, or say what to do"
            rows={2}
            maxLength={status?.max_message_chars}
            value={draft}
            disabled={off}
            onChange={(e) => {
              setDraft(e.target.value);
              setWarned(false);
            }}
            onKeyDown={(e) => {
              if (e.key !== "Enter" || e.shiftKey || e.nativeEvent.isComposing) return;
              e.preventDefault();
              setHistory(false);
              submit();
            }}
            className="max-h-40 min-w-0 flex-1 resize-none"
          />
          {chat.streaming ? (
            <IconButton variant="secondary" tooltip={false} label="Stop" onClick={chat.stop}>
              <Square aria-hidden className="size-3.5" />
            </IconButton>
          ) : (
            <IconButton type="submit" variant="primary" tooltip={false} label="Send" disabled={off || !draft.trim()}>
              <Send aria-hidden className="size-4" />
            </IconButton>
          )}
        </div>
      </form>
    </div>
  );

  return (
    <>
      {wide ? (
        <aside aria-label="Assistant" hidden={!request.open} className="sticky top-0 z-20 flex h-dvh w-95 shrink-0 flex-col border-l border-border bg-bg-elevated [&[hidden]]:hidden">
          {view}
        </aside>
      ) : (
        <Drawer open={request.open} onClose={onClose} label="Assistant" side="right" className="w-[min(380px,100vw)]! max-w-none! max-sm:w-screen!">
          {view}
        </Drawer>
      )}
      {/* outside the panel: it shows even when the panel has been closed meanwhile */}
      <OnceDialog secret={secrets[0] ?? null} onClose={() => setSecrets((q) => q.slice(1))} />
    </>
  );
}
