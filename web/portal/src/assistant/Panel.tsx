// SPDX-License-Identifier: Apache-2.0
// The assistant (docs/review/2026-11-30-assistant-ux.md 4): docked beside the page on a wide window, a sheet over it
// on a narrower one, the whole screen on a phone. A chunk of its own, fetched when somebody opens it.
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore, type KeyboardEvent, type PointerEvent } from "react";
import { useRouter, useRouterState } from "@tanstack/react-router";
import { Ellipsis, History as HistoryIcon, Info, Keyboard, Settings, SquarePen, X } from "lucide-react";
import { answerText } from "./answers";
import { useChat, type Item, type Sent } from "./chat";
import { About, Composer } from "./Composer";
import { Conversation, type Place } from "./Conversation";
import { History } from "./History";
import { Welcome } from "./Welcome";
import type { Availability } from "../app/assistant";
import type { PanelNews, PanelRequest } from "../app/AssistantGate";
import { pagePath, TENANT_NAV } from "../app/nav";
import { useCurrentTenant } from "../app/queries";
import { useOrganisationName } from "../app/Rail";
import { isMac } from "../app/shortcuts";
import { InlineAlert } from "../ui/Alert";
import { Seal } from "../ui/Avatar";
import { Button } from "../ui/Button";
import { Dialog } from "../ui/Dialog";
import { Drawer } from "../ui/Drawer";
import { IconButton } from "../ui/IconButton";
import { Kbd } from "../ui/Kbd";
import { Menu, MenuItem } from "../ui/Menu";
import { OnceDialog, type Once } from "../ui/OnceDialog";
import { usePresence } from "../ui/presence";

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

// conveniences of this browser only: a private window forgets them
function read(key: string): string | null {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}
function write(key: string, value: string) {
  try {
    localStorage.setItem(key, value);
  } catch {
    // said, or set, again next time
  }
}
const seenKey = (tid: string) => `matura.portal.assistant.seen.${tid}`;

// the docked panel's width
const WIDTH_KEY = "matura.portal.assistant.width";
const WIDTH = { min: 360, usual: 400, max: 640 };
const within = (width: number) => Math.round(Math.min(WIDTH.max, Math.max(WIDTH.min, width)));

// what a page's open record is called in the context line
const RECORDS: Record<string, string> = { "/t/$tid/members": "member", "/t/$tid/apps": "app", "/t/$tid/agents": "agent", "/t/$tid/workspaces": "workspace", "/t/$tid/invitations": "invitation" };

export default function Panel({
  tid,
  status,
  request,
  onClose,
  onNews,
}: {
  tid: string;
  status: Availability | undefined;
  request: PanelRequest;
  onClose: () => void;
  onNews?: (news: PanelNews) => void;
}) {
  const wide = useWide();
  const router = useRouter();
  const [secrets, setSecrets] = useState<Once[]>([]);
  const chat = useChat(tid, useCallback((s: Once) => setSecrets((q) => [...q, s]), []));
  // held here, so that closing the sheet loses nothing
  const [draft, setDraft] = useState(request.draft);
  const [history, setHistory] = useState(false);
  const [first, setFirst] = useState(() => read(seenKey(tid)) !== "1");
  const [dialog, setDialog] = useState<"about" | "keys" | null>(null);
  const [warned, setWarned] = useState(false);
  // the person took the page hint away, for this conversation
  const [noPage, setNoPage] = useState(false);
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
  const title = TENANT_NAV.flatMap((g) => g.items).find((i) => i.to === page)?.label ?? "This page";
  const context = noPage ? "" : record ? `${title} · one ${RECORDS[page] ?? "record"} open` : title;

  const input = useRef<HTMLTextAreaElement>(null);
  const view = useRef<HTMLDivElement>(null);
  const log = useRef<HTMLDivElement>(null);
  const place = useRef<Place>({ mode: "end", top: 0 }).current;
  const historyButton = useRef<HTMLButtonElement>(null);
  const backToButton = useRef(false);
  useEffect(() => {
    if (request.open) input.current?.focus();
  }, [request.open, request.n, wide]);
  useEffect(() => {
    if (!history && backToButton.current) historyButton.current?.focus();
    backToButton.current = false;
  }, [history]);
  const back = () => {
    backToButton.current = true;
    setHistory(false);
  };

  // the question whose answer is being written in the composer ("Something else…")
  const [elsewhere, setElsewhere] = useState("");
  // what Arrow Up brought back
  const recalled = useRef("");
  /** Sends a turn. giveBack: what the composer has again when it was not taken. */
  const say = async (sent: Sent, giveBack = "", about = "") => {
    place.mode = "anchor";
    if (first) {
      write(seenKey(tid), "1");
      setFirst(false);
    }
    setElsewhere("");
    const taken = await chat.send(sent, noPage ? {} : { page, record: record || undefined });
    // once its conversation is gone, what was brought back from it does not go into another one
    const stays = giveBack === recalled.current && !chat.current();
    if (taken || !giveBack || stays) return;
    setDraft((now) => now || giveBack);
    setElsewhere(about);
  };
  const message = (text: string): Sent => ({ turn: { message: text }, shown: text, typed: true });
  /** An answer to a question: the server writes the person's message from it, shown here the same way. */
  const answer = (item: Extract<Item, { kind: "ask" }>, picked: string[][], other: string | null = null) => {
    const questions = item.ask.questions ?? [];
    const values = questions.map((_, i) => (picked[i] ?? []).map((v) => v.trim()).filter(Boolean));
    if (SECRET.test([...values.flat(), other ?? ""].join("\n"))) return setWarned(true);
    const body = { ask_id: item.ask.id ?? item.key, values, other };
    if (other !== null) setDraft("");
    void say({ turn: { answer: body }, shown: answerText(questions, body), typed: false }, other ?? "", other === null ? "" : item.key);
  };
  // the last question, while nothing has followed it
  const latest = chat.items.filter((i) => i.kind === "ask" || i.kind === "user").at(-1);
  const pending = latest?.kind === "ask" && latest.ask.questions?.length ? latest : undefined;
  const submit = () => {
    const text = draft.trim();
    if (!text || chat.streaming) return;
    if (SECRET.test(text)) return setWarned(true);
    if (pending && pending.key === elsewhere) return answer(pending, pending.picked, text);
    setDraft("");
    void say(message(text), text);
  };
  const retry = (sent: Sent) => {
    const { turn } = sent;
    const text = "message" in turn ? turn.message : "answer" in turn ? (turn.answer.other ?? "") : "";
    const held = !!text && draft.trim() === text.trim();
    if (held) setDraft("");
    void say(sent, held ? text : "");
  };
  const recall = () => {
    const last = chat.items.reduce((text, i) => (i.kind === "user" && i.typed ? i.text : text), "");
    if (!last) return;
    recalled.current = last;
    setDraft(last);
  };
  /** Before another conversation is shown: what was brought back from this one does not go into it. */
  const leaving = () => {
    if (draft && draft === recalled.current) setDraft("");
    setNoPage(false);
    setElsewhere("");
  };
  const fresh = () => {
    leaving();
    place.mode = "end";
    chat.fresh();
    setHistory(false);
    input.current?.focus();
  };

  /** Gets the sheet out of the way of the page. */
  const leave = () => {
    if (!wide) onClose();
  };
  const go = (path: string, search?: object, hash?: string) => {
    leave();
    void router.navigate({ to: path, search, hash } as never);
  };
  const settings = () => go(`/t/${encodeURIComponent(tid)}/settings`, undefined, "settings-assistant");

  // when a question or a form arrives and the person is waiting in the empty composer, the focus goes to it
  const wasStreaming = useRef(false);
  const [answered, setAnswered] = useState(false);
  useEffect(() => {
    const ended = wasStreaming.current && !chat.streaming;
    wasStreaming.current = chat.streaming;
    if (!ended) return;
    if (!request.open) setAnswered(true);
    else if (document.activeElement === input.current && !draft) {
      const from = chat.items.reduce((at, i, n) => (i.kind === "user" ? n : at), -1);
      if (!chat.items.slice(from + 1).some((i) => i.kind === "ask" || i.kind === "form")) return;
      const card = Array.from(log.current?.querySelectorAll<HTMLElement>("[data-input-card]") ?? []).at(-1);
      (card?.querySelector<HTMLElement>("[data-autofocus]") ?? card?.querySelector<HTMLElement>("input, select, button"))?.focus();
    }
  }, [chat.streaming, chat.items, request.open, draft]);
  if (answered && request.open) setAnswered(false);

  // proposals waiting for the person, counted again when the next of them expires
  const [, setNow] = useState(0);
  const expiries = chat.items.flatMap((i) => (i.kind === "action" && i.action.state === "proposed" ? [Date.parse(i.action.expires_at)] : [])).filter((at) => at > Date.now());
  const waiting = expiries.length;
  const next = waiting ? Math.min(...expiries) : 0;
  useEffect(() => {
    if (!next) return;
    const timer = setTimeout(() => setNow(Date.now()), Math.min(next - Date.now(), 2 ** 31 - 1));
    return () => clearTimeout(timer);
  }, [next]);
  useEffect(() => onNews?.({ waiting, answered }), [onNews, waiting, answered]);

  const off = !!status && !status.enabled && !chat.streaming;
  const left = status?.turns_left_today ?? 0;
  const spent = !!status?.enabled && left <= 0 && !chat.streaming;
  const blocked = off || spent;
  const unavailable = off ? (
    <InlineAlert tone="info">
      <p>
        {status?.reason === "organisation"
          ? `The assistant was turned off for ${name}. Your conversations are kept until they expire.`
          : "The assistant is not available here at the moment."}
      </p>
      {status?.organisation?.can_change ? (
        <Button size="sm" className="mt-1.5" onClick={settings}>
          Open Settings
        </Button>
      ) : null}
    </InlineAlert>
  ) : spent ? (
    <InlineAlert tone="info">
      You have reached today's limit of messages. It starts again tomorrow.{canManage && (status.level ?? "all") === "all" ? " Task forms still work." : ""}
    </InlineAlert>
  ) : null;

  const [width, setWidth] = useState(() => within(Number(read(WIDTH_KEY)) || WIDTH.usual));
  const resize = (to: number) => {
    const w = within(to);
    setWidth(w);
    write(WIDTH_KEY, String(w));
  };
  const aside = useRef<HTMLElement>(null);
  const { present, closing } = usePresence(request.open, aside);
  // through the CSS object model, which the Content-Security-Policy allows (a style attribute in markup it would not)
  useLayoutEffect(() => aside.current?.style.setProperty("--assistant-w", `${width}px`), [width, wide]);
  const drag = {
    onPointerDown: (e: PointerEvent<HTMLDivElement>) => {
      e.preventDefault();
      e.currentTarget.setPointerCapture?.(e.pointerId);
    },
    onPointerMove: (e: PointerEvent<HTMLDivElement>) => {
      if (e.currentTarget.hasPointerCapture?.(e.pointerId)) resize(window.innerWidth - e.clientX);
    },
    onDoubleClick: () => resize(WIDTH.usual),
    onKeyDown: (e: KeyboardEvent) => {
      // the handle is the left edge: moving it left makes the panel wider
      const to = { ArrowLeft: width + 16, ArrowRight: width - 16, Home: WIDTH.usual }[e.key];
      if (to === undefined) return;
      e.preventDefault();
      resize(to);
    },
  };

  const startTask = (id: string) => {
    place.mode = "end";
    input.current?.focus();
    void chat.startTask(id);
  };

  const escape = (e: KeyboardEvent) => {
    if (e.key !== "Escape" || e.defaultPrevented || e.nativeEvent.isComposing) return;
    const from = e.target as Element;
    const dialogAround = from.closest("dialog");
    // a menu, or a dialog opened from the panel, takes its own Escape
    if (from.closest('[role="menu"]') || (dialogAround && view.current?.contains(dialogAround))) return;
    if (chat.streaming) chat.stop();
    else if (history) back();
    else if (wide) onClose();
    else return; // the sheet closes itself
    e.preventDefault();
  };

  const body = (
    <div ref={view} className="flex min-h-0 flex-1 flex-col text-body" onKeyDown={escape}>
      {history ? (
        <History
          base={chat.base}
          current={chat.current()}
          onBack={back}
          onClose={onClose}
          onOpen={(c) => {
            leaving();
            setHistory(false);
            place.mode = "end";
            void chat.open(c);
            input.current?.focus();
          }}
          onDeleted={(id) => {
            if (id !== "all" && id !== chat.current()) return;
            leaving();
            chat.fresh();
          }}
        />
      ) : (
        <>
          <div className="flex h-12 shrink-0 items-center gap-1 border-b border-border px-3">
            <Seal name={name} id={tid} size="sm" />
            <div className="min-w-0 flex-1 leading-tight">
              <h2 className="text-body font-semibold">Assistant</h2>
              <p className="truncate text-caption text-fg-muted">{name}</p>
            </div>
            <IconButton size="sm" placement="bottom" label="New conversation" onClick={fresh}>
              <SquarePen aria-hidden className="size-4" />
            </IconButton>
            <IconButton ref={historyButton} size="sm" placement="bottom" label="History" onClick={() => setHistory(true)}>
              <HistoryIcon aria-hidden className="size-4" />
            </IconButton>
            <Menu
              align="end"
              trigger={({ open, toggle }) => (
                <IconButton size="sm" placement="bottom" label="More" aria-haspopup="menu" aria-expanded={open} onClick={toggle}>
                  <Ellipsis aria-hidden className="size-4" />
                </IconButton>
              )}
            >
              {(close) => {
                const item = (label: string, icon: typeof Info, run: () => void) => {
                  const Icon = icon;
                  return (
                    <MenuItem
                      icon={<Icon aria-hidden />}
                      onSelect={() => {
                        close();
                        run();
                      }}
                    >
                      {label}
                    </MenuItem>
                  );
                };
                return (
                  <>
                    {item("About and privacy", Info, () => setDialog("about"))}
                    {item("Keyboard shortcuts", Keyboard, () => setDialog("keys"))}
                    {canManage ? item("Assistant settings", Settings, settings) : null}
                  </>
                );
              }}
            </Menu>
            <IconButton size="sm" placement="bottom" label="Close assistant" onClick={onClose}>
              <X aria-hidden className="size-4" />
            </IconButton>
          </div>
          <Conversation
            logRef={log}
            place={place}
            shown={request.open}
            items={chat.items}
            streaming={chat.streaming}
            blocked={blocked}
            off={off}
            confirming={chat.confirming}
            welcome={
              <Welcome
                name={name}
                page={page}
                manager={canManage}
                status={status}
                first={first}
                disabled={blocked || chat.streaming}
                noTasks={off || chat.streaming}
                onSay={(text) => {
                  input.current?.focus();
                  void say(message(text), text);
                }}
                onTask={startTask}
              />
            }
            tid={tid}
            go={go}
            leave={leave}
            onAnswer={(item, picked) => {
              input.current?.focus();
              answer(item, picked);
            }}
            onElse={(item) => {
              setElsewhere(item.key);
              input.current?.focus();
            }}
            onChoose={(choice) => {
              input.current?.focus();
              // an older server's choice: the model's words, never handed back as the person's own
              void say({ turn: { message: choice }, shown: choice, typed: false });
            }}
            onAskAgain={(text) => {
              input.current?.focus();
              void say(message(text));
            }}
            onRetry={(sent) => {
              input.current?.focus();
              retry(sent);
            }}
            onProposeAgain={({ action, changed }) => {
              input.current?.focus();
              // only which proposal is sent: the server writes the sentence
              void say({ turn: { repeat: { action_id: action.id } }, shown: `${changed ? "The record changed. " : ""}Please propose this again: ${action.card.title}`, typed: false });
            }}
            onTask={startTask}
            onForm={(key, change) => ("ask" in change ? chat.patchItem(key, "ask", { picked: change.ask, error: undefined }) : chat.patchItem(key, "form", change))}
            onFindAsk={chat.searchAsk}
            onFindForm={chat.searchForm}
            onFormSubmit={(item) => void chat.submitTask(item)}
            onFormEdit={(item, waiting) => void chat.editTask(item, waiting)}
            onFormCancel={(item) => {
              input.current?.focus();
              void chat.cancelTask(item);
            }}
            onNext={(what) => {
              if (what === "new") return fresh();
              if (what === "check") chat.check();
              else chat.checkStopped();
              input.current?.focus();
            }}
            onConfirm={(id, typed) => void chat.confirm(id, typed)}
            onConfirmAll={(ids) => void chat.confirmAll(ids)}
            onCancel={(id) => {
              input.current?.focus();
              void chat.cancel(id);
            }}
          />
        </>
      )}
      <Composer
        input={input}
        draft={draft}
        onDraft={(text) => {
          setDraft(text);
          setWarned(false);
        }}
        onSubmit={() => {
          setHistory(false);
          submit();
        }}
        onRecall={recall}
        onStop={chat.stop}
        streaming={chat.streaming}
        warned={warned}
        blocked={unavailable}
        label={status?.label}
        maxLength={status?.max_message_chars}
        page={context}
        onDropPage={() => setNoPage(true)}
        left={status?.enabled ? left : undefined}
        shown={request.open}
      />
      <Dialog open={dialog === "about"} onClose={() => setDialog(null)} title="About and privacy" size="sm">
        <div className="text-body">
          <About label={status?.label} />
        </div>
      </Dialog>
      <Dialog open={dialog === "keys"} onClose={() => setDialog(null)} title="Keyboard shortcuts" size="sm">
        <dl className="flex flex-col gap-2 text-body">
          {[
            [isMac() ? "⌘ J" : "Ctrl J", "Open or close the assistant"],
            ["Enter", "Send"],
            ["Shift Enter", "New line"],
            ["Escape", "Stop an answer; otherwise go back or close"],
            ["Arrow Up", "In an empty field: bring back your last message"],
            ["1 to 9", "Choose an option of a question"],
          ].map(([keys, does]) => (
            <div key={keys} className="flex items-center justify-between gap-3">
              <dt>
                <Kbd>{keys}</Kbd>
              </dt>
              <dd className="text-right text-fg-muted">{does}</dd>
            </div>
          ))}
        </dl>
      </Dialog>
    </div>
  );

  return (
    <>
      {wide ? (
        <aside
          ref={aside}
          aria-label="Assistant"
          hidden={!present}
          inert={closing}
          data-closing={closing || undefined}
          className="assistant-dock sticky top-0 z-20 flex h-dvh w-(--assistant-w) shrink-0 flex-col border-l border-border bg-bg-elevated [&[hidden]]:hidden"
        >
          {body}
          {/* after the content, so that Tab reaches the header first */}
          <div
            role="separator"
            aria-orientation="vertical"
            aria-label="Resize the assistant"
            aria-valuemin={WIDTH.min}
            aria-valuemax={WIDTH.max}
            aria-valuenow={width}
            tabIndex={0}
            className="absolute inset-y-0 left-0 w-1.5 cursor-col-resize touch-none outline-none hover:bg-border-strong focus-visible:bg-accent"
            {...drag}
          />
        </aside>
      ) : (
        <Drawer open={request.open} onClose={onClose} label="Assistant" side="right" className="w-[min(440px,100vw)]! max-w-none! max-sm:w-screen!">
          {body}
        </Drawer>
      )}
      {/* outside the panel: it shows even when the panel has been closed meanwhile */}
      <OnceDialog secret={secrets[0] ?? null} onClose={() => setSecrets((q) => q.slice(1))} />
    </>
  );
}
