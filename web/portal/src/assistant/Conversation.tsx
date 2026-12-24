// SPDX-License-Identifier: Apache-2.0
// The body of the panel: the conversation's messages, steps, cards and notices, and where it is scrolled to. A new
// message goes to the top and its answer grows below it; a reader who scrolls or selects is never moved.
import { useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from "react";
import { Link } from "@tanstack/react-router";
import { ArrowDown, Check, ChevronRight, Copy, FileText, Minus, RotateCcw, Sparkles, X } from "lucide-react";
import { ActionCard } from "./ActionCard";
import { Ask } from "./Ask";
import type { FormItem, Item, Notice as Said, Sent, Step } from "./chat";
import { Handoff } from "./Handoff";
import { portalPath, webAddress } from "./links";
import { Markdown, type LinkTo } from "./Markdown";
import { NextSteps } from "./NextSteps";
import { Notice } from "./Notice";
import { TaskForm } from "./TaskForm";
import type { Citation, TaskField } from "./types";
import { Button } from "../ui/Button";
import { useCopy } from "../ui/Copy";
import { IconButton } from "../ui/IconButton";
import { Spinner } from "../ui/Spinner";

/**
 * Where the body is scrolled to, kept outside it so that closing the panel loses nothing. anchor: the message just
 * sent stays in view at the top; end: the latest is shown; stay: the person moved, and nothing moves them.
 */
export interface Place {
  mode: "anchor" | "end" | "stay";
  top: number;
}

const SCROLL_KEYS = new Set(["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "]);

const selecting = (inside: Element) => {
  const s = window.getSelection?.();
  return !!s && !s.isCollapsed && !!s.anchorNode && inside.contains(s.anchorNode);
};

/** The mark for what a model wrote. */
const Mark = () => (
  <p className="flex items-center gap-1.5 text-caption text-fg-muted">
    <Sparkles aria-hidden className="size-3.5 text-accent-text" />
    Assistant
  </p>
);

function StepIcon({ state }: { state: Step["state"] }) {
  if (state === "running") return <Spinner className="size-3.5 motion-reduce:animate-none" />;
  if (state === "done") return <Check aria-hidden className="size-3.5 text-success" />;
  if (state === "refused") return <X aria-hidden className="size-3.5 text-danger" />;
  return <Minus aria-hidden className="size-3.5" />;
}

const SAID = { running: "In progress", done: "Done", refused: "Refused", ended: "Not finished" };

function Steps({ steps, folded }: { steps: Step[]; folded: boolean }) {
  // what the person chose, over what the answer's progress would show
  const [chosen, setChosen] = useState<boolean | null>(null);
  const open = chosen ?? (!folded || steps.some((s) => s.state === "running"));
  return (
    <div className="flex flex-col items-start gap-1 text-small text-fg-muted">
      {folded ? (
        <button type="button" aria-expanded={open} onClick={() => setChosen(!open)} className="inline-flex min-h-(--control-h-sm) items-center gap-1 rounded-sm hover:text-fg">
          <ChevronRight aria-hidden className={open ? "size-3.5 rotate-90" : "size-3.5"} />
          Checked {steps.length} thing{steps.length === 1 ? "" : "s"}
        </button>
      ) : null}
      {open ? (
        <ul aria-label="What was checked" className="flex flex-col gap-1">
          {steps.map((s, n) => (
            <li key={n} className="flex items-center gap-2">
              <StepIcon state={s.state} />
              <span className="min-w-0 break-words">{s.label}</span>
              <span className="sr-only">{SAID[s.state]}</span>
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  );
}

const chip = "inline-flex min-h-(--control-h-sm) items-center gap-1 rounded-full border border-border bg-bg-subtle px-2.5 text-caption";

function Sources({ citations }: { citations: Citation[] }) {
  const [all, setAll] = useState(false);
  const shown = all ? citations : citations.slice(0, 3);
  return (
    <ul aria-label="Sources" className="flex flex-wrap gap-1.5">
      {shown.map((c, n) => (
        <li key={c.id} className={chip}>
          <FileText aria-hidden className="size-3 shrink-0 text-fg-muted" />
          <span aria-hidden className="text-fg-muted">
            {n + 1}
          </span>
          {webAddress(c.url) ? (
            <a href={c.url} target="_blank" rel="noopener noreferrer" className="text-accent-text hover:underline">
              {c.title}
            </a>
          ) : (
            c.title
          )}
        </li>
      ))}
      {citations.length > shown.length ? (
        <li className="flex">
          <button type="button" onClick={() => setAll(true)} className={`${chip} hover:bg-bg-muted`}>
            +{citations.length - shown.length} more
          </button>
        </li>
      ) : null}
    </ul>
  );
}

function AnswerTools({ text, onAgain }: { text: string; onAgain?: () => void }) {
  const { state, copy } = useCopy();
  return (
    <div className="flex items-center justify-end gap-1 opacity-0 group-focus-within:opacity-100 group-hover:opacity-100 pointer-coarse:opacity-100">
      {state === "failed" ? <span className="text-caption text-fg-muted">Couldn't copy. Select the text instead.</span> : null}
      <IconButton size="sm" label="Copy answer" onClick={() => void copy(text)}>
        <Copy aria-hidden className="size-3.5" />
      </IconButton>
      {onAgain ? (
        <IconButton size="sm" label="Ask again" onClick={onAgain}>
          <RotateCcw aria-hidden className="size-3.5" />
        </IconButton>
      ) : null}
    </div>
  );
}

export function Conversation({
  logRef,
  place,
  shown,
  items,
  streaming,
  blocked,
  off,
  confirming,
  welcome,
  tid,
  go,
  leave,
  onAnswer,
  onElse,
  onChoose,
  onAskAgain,
  onRetry,
  onProposeAgain,
  onTask,
  onForm,
  onFindAsk,
  onFindForm,
  onFormSubmit,
  onFormEdit,
  onFormCancel,
  onNext,
  onConfirm,
  onConfirmAll,
  onCancel,
}: {
  logRef: RefObject<HTMLDivElement | null>;
  place: Place;
  shown: boolean;
  items: Item[];
  streaming: boolean;
  /** No message can be sent: the assistant is off here, or today's are used up. */
  blocked: boolean;
  /** The assistant is off here: no form works either. */
  off: boolean;
  confirming: string[];
  welcome: ReactNode;
  tid: string;
  /** Follows a link to a portal page. */
  go: (path: string, search?: object) => void;
  /** Gets a panel that covers the page out of the way. */
  leave: () => void;
  onAnswer: (item: Extract<Item, { kind: "ask" }>, picked: string[][]) => void;
  /** The answer to a question is written in the composer. */
  onElse: (item: Extract<Item, { kind: "ask" }>) => void;
  /** An older server's choice. */
  onChoose: (choice: string) => void;
  /** Sends a message of this conversation once more. */
  onAskAgain: (message: string) => void;
  onRetry: (sent: Sent) => void;
  onProposeAgain: (item: Extract<Item, { kind: "action" }>) => void;
  onTask: (id: string) => void;
  /** What the person does in a form: item is its key. */
  onForm: (item: string, change: Partial<FormItem> | { ask: string[][] }) => void;
  /** Search the records of a question or a form's field that has more than it lists. */
  onFindAsk: (item: Extract<Item, { kind: "ask" }>, n: number, q: string) => Promise<void>;
  onFindForm: (item: FormItem, field: TaskField, q: string, parent?: string) => Promise<void>;
  onFormSubmit: (item: FormItem) => void;
  onFormEdit: (item: FormItem, waiting?: string) => void;
  onFormCancel: (item: FormItem) => void;
  onNext: (next: NonNullable<Said["next"]>) => void;
  onConfirm: (id: string, typed?: string) => void;
  onConfirmAll: (ids: string[]) => void;
  onCancel: (id: string) => void;
}) {
  const [away, setAway] = useState(false);
  const restored = useRef(false);
  const measure = (el: Element) => setAway(el.scrollHeight - el.scrollTop - el.clientHeight > 40);
  useLayoutEffect(() => {
    const el = logRef.current;
    if (!el) return;
    // a hidden panel may forget where it was: it is put back when it shows again
    if (!shown) {
      restored.current = false;
      return;
    }
    if (!selecting(el)) {
      if (place.mode === "end") el.scrollTop = el.scrollHeight;
      else if (place.mode === "anchor") {
        const mine = Array.from(el.querySelectorAll<HTMLElement>("[data-mine]")).at(-1);
        if (mine) {
          const box = mine.getBoundingClientRect();
          const top = box.top - el.getBoundingClientRect().top + el.scrollTop;
          // the message at the top; a message taller than the body gives way to the start of the answer
          el.scrollTop = Math.max(top - 12, top + box.height - el.clientHeight + 64, 0);
        }
      } else if (!restored.current) el.scrollTop = place.top;
    }
    restored.current = true;
    // once the answer has ended, nothing is followed any more: typing into a form must not move the reader
    if (!streaming && items.length) place.mode = "stay";
    place.top = el.scrollTop;
    measure(el);
  }, [items, streaming, shown, logRef, place]);
  const moved = () => {
    place.mode = "stay";
  };

  const cited = new Set(items.flatMap((i) => (i.kind === "answer" ? i.citations.map((c) => c.url) : [])));
  const link: LinkTo = (href, children) => {
    const path = portalPath(href, tid);
    if (path) {
      return (
        <Link
          to={path as "/"}
          onClick={(e) => {
            if (e.button || e.metaKey || e.ctrlKey || e.shiftKey) return;
            leave();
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

  const lastUser = items.reduce((at, i, n) => (i.kind === "user" ? n : at), -1);
  const lastAnswer = items.reduce((at, i, n) => (i.kind === "answer" ? n : at), -1);
  const lastAsk = items.reduce((at, i, n) => (i.kind === "ask" ? n : at), -1);
  const asked = items[lastUser];
  const forms = new Set(items.flatMap((i) => (i.kind === "form" ? [i.form.id] : [])));
  // a form's proposals are shown inside its card
  const inForm = (i: Item) => i.kind === "action" && !!i.action.card.form_id && forms.has(i.action.card.form_id);

  const action = (item: Extract<Item, { kind: "action" }>, more: { bare?: boolean; onEdit?: () => void; onCancel?: () => void } = {}) => {
    const { page, page_title } = item.action.card;
    const path = page && page_title ? portalPath(page, tid) : null;
    return (
      <ActionCard
        item={item}
        busy={confirming.includes(item.action.id)}
        onConfirm={(typed) => onConfirm(item.action.id, typed)}
        onCancel={() => onCancel(item.action.id)}
        onAskAgain={() => onProposeAgain(item)}
        onOpen={path ? () => go(path) : undefined}
        {...more}
      />
    );
  };

  /** The changes of one answer that may be confirmed with one press, listed after the last of them. A change proposed
   * after the conversation read the organisation's data is confirmed on its own card (the server refuses it in a batch). */
  const batch = (item: Item): ReactNode => {
    if (item.kind !== "action" || inForm(item)) return null;
    const open = items.filter(
      (i): i is Extract<Item, { kind: "action" }> =>
        i.kind === "action" && !inForm(i) && i.action.turn_seq === item.action.turn_seq && i.action.class === "change" && !i.action.card.tainted && i.action.state === "proposed" && Date.parse(i.action.expires_at) > Date.now(),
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
        <Button
          size="sm"
          variant="primary"
          loading={ids.some((id) => confirming.includes(id))}
          onClick={() => {
            logRef.current?.focus();
            onConfirmAll(ids);
          }}
        >
          Confirm all {some.length} changes
        </Button>
      </div>
    );
  };

  const row = (item: Item, n: number): ReactNode => {
    // one mark for each stretch of what the model wrote
    const before = items[n - 1]?.kind;
    const busy = streaming || blocked;
    const mark = before === "steps" || before === "answer" ? null : <Mark />;
    switch (item.kind) {
      case "user":
        return (
          <p data-mine className="ml-8 self-end rounded-md bg-accent-subtle px-3 py-2 break-words whitespace-pre-wrap">
            <span className="sr-only">You: </span>
            {item.text}
          </p>
        );
      case "steps":
        return (
          <div className="flex flex-col gap-1">
            {mark}
            <Steps steps={item.steps} folded={item.folded} />
          </div>
        );
      case "answer":
        return (
          <div className="group flex flex-col gap-2">
            {mark}
            {/* while the words arrive nothing is read out; the finished answer is a new element, read once, whole */}
            <div key={item.live ? "live" : "done"} aria-live={item.live ? "off" : undefined} className={item.live ? "assistant-live" : undefined}>
              <Markdown text={item.text} link={link} />
            </div>
            {item.citations.length ? <Sources citations={item.citations} /> : null}
            {!item.live && item.text ? (
              <AnswerTools text={item.text} onAgain={n === lastAnswer && n > lastUser && asked?.kind === "user" && asked.typed && !busy ? () => onAskAgain(asked.text) : undefined} />
            ) : null}
          </div>
        );
      case "ask": {
        // answered once the person said something after it; a newer question takes its place
        const next = items.slice(n + 1).find((i) => i.kind === "user");
        return (
          <Ask
            ask={item.ask}
            picked={item.picked}
            error={item.error}
            answered={next?.kind === "user" ? next.text : n < lastAsk ? "" : undefined}
            disabled={busy}
            onPick={(picked) => onForm(item.key, { ask: picked })}
            onSend={(picked) => onAnswer(item, picked)}
            onElse={() => onElse(item)}
            onChoice={onChoose}
            onFind={(n, q) => onFindAsk(item, n, q)}
          />
        );
      }
      case "action":
        return action(item);
      case "form": {
        const proposed = items.filter((i): i is Extract<Item, { kind: "action" }> => i.kind === "action" && i.action.card.form_id === item.form.id).at(-1);
        return (
          <TaskForm
            item={item}
            proposal={proposed?.action}
            disabled={off}
            onChange={(change) => onForm(item.key, change)}
            onSubmit={() => onFormSubmit(item)}
            onCancel={() => onFormCancel(item)}
            onFind={(field, q, parent) => onFindForm(item, field, q, parent)}
            review={
              proposed
                ? (edit) =>
                    action(proposed, {
                      bare: true,
                      onEdit: edit ? () => onFormEdit(item, edit === "waiting" ? proposed.action.id : undefined) : undefined,
                    })
                : undefined
            }
          />
        );
      }
      case "handoff":
        return <Handoff handoff={item.handoff} tid={tid} go={go} />;
      case "next":
        return <NextSteps steps={item.steps} disabled={streaming || off} onTask={onTask} onPage={(page) => { const path = portalPath(page, tid); if (path) go(path); }} />;
      case "notice":
        return <Notice notice={item} onNext={onNext} onAgain={busy ? undefined : onRetry} />;
    }
  };

  return (
    <div className="@container relative flex min-h-0 flex-1 flex-col">
      <div
        ref={logRef}
        role="log"
        aria-label="Conversation"
        aria-relevant="additions"
        tabIndex={0}
        onScroll={(e) => {
          place.top = e.currentTarget.scrollTop;
          measure(e.currentTarget);
        }}
        onWheel={moved}
        onTouchStart={moved}
        onPointerDown={moved}
        onKeyDown={(e) => SCROLL_KEYS.has(e.key) && moved()}
        className="relative flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-3"
      >
        {items.length ? null : welcome}
        {items.map((item, n) =>
          inForm(item) ? null : (
            <div key={item.key} data-item={item.kind} className="fade-in flex flex-col gap-3">
              {row(item, n)}
              {batch(item)}
            </div>
          ),
        )}
        {streaming && items.at(-1)?.kind === "user" ? (
          <p className="flex items-center gap-1.5 text-small text-fg-muted">
            Thinking
            <span aria-hidden className="assistant-dots inline-flex gap-0.5">
              <span>.</span>
              <span>.</span>
              <span>.</span>
            </span>
          </p>
        ) : null}
      </div>
      {away && items.length ? (
        // placed by a wrapper, which the tooltip's own element leaves where it is
        <div className="absolute inset-x-0 bottom-2 mx-auto w-fit">
          <IconButton
            variant="secondary"
            label="Go to the latest"
            className="rounded-full! shadow-2"
            onClick={() => {
              const el = logRef.current;
              if (!el) return;
              place.mode = "end";
              el.scrollTop = el.scrollHeight;
              setAway(false);
              el.focus();
            }}
          >
            <ArrowDown aria-hidden className="size-4" />
          </IconButton>
        </div>
      ) : null}
    </div>
  );
}
