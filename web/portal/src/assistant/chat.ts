// SPDX-License-Identifier: Apache-2.0
// One conversation as the panel shows it: sending a message and reading the answer as it arrives, confirming and
// cancelling proposals, task forms, and reading the conversation again when the stream drops. The server keeps the truth; what a
// confirmation answers is never kept here beyond the shown-once dialog.
import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { labelsOnly } from "./answers";
import { oneTimeValues } from "./oneTime";
import { readEvents } from "./stream";
import type { Action, Ask, AskOption, Citation, Conversation, Handoff, Message, NextStep, Outcome, Question, TaskField, TaskValues, TaskWidget, Thread, Turn } from "./types";
import { useApp } from "../app/context";
import { ApiError } from "../lib/api";
import { errorText, sentence } from "../lib/errors";
import type { Once } from "../ui/OnceDialog";

export type Item =
  /** typed: the person's own words, which alone may be brought back or sent again as a message. */
  | { kind: "user"; key: string; text: string; typed: boolean }
  /** live while the answer's words are still arriving. */
  | { kind: "answer"; key: string; text: string; citations: Citation[]; live?: boolean }
  /** What the assistant looked at for one answer; folded once the answer is being written. */
  | { kind: "steps"; key: string; steps: Step[]; folded: boolean }
  | { kind: "action"; key: string; action: Action; note?: string; changed?: boolean }
  /** picked: what is chosen so far, for each question; error: why the server refused the answer. */
  | { kind: "ask"; key: string; ask: Ask; picked: string[][]; error?: string }
  | { kind: "handoff"; key: string; handoff: Handoff }
  | { kind: "next"; key: string; steps: NextStep[] }
  | FormItem
  | Notice;

/** A task form and where the person is in it: kept here, so that History or a closed panel loses nothing. */
export interface FormItem {
  kind: "form";
  key: string;
  form: TaskWidget;
  values: TaskValues;
  step: number;
  /** The names still marked as filled in by the assistant. */
  suggested: string[];
  /** The fields are shown again, in place of the review. */
  editing: boolean;
  errors: Record<string, string>;
  note?: string;
  busy?: boolean;
  /** The person started it: the focus goes to it. */
  focus?: boolean;
}

/** What goes out again: the same body, and what the person's bubble shows for it. */
export interface Sent {
  turn: Turn;
  shown: string;
  typed: boolean;
}

/** ended: it was running when the answer stopped, and nothing says how it went. */
export interface Step {
  id: string;
  label: string;
  state: "running" | "done" | "refused" | "ended";
}

export interface Notice {
  kind: "notice";
  key: string;
  text: string;
  tone: "info" | "warning" | "danger";
  /** check and stopped read the conversation again; new starts one. */
  next?: "check" | "stopped" | "new";
  /** What failed, which "Try again" sends once more. */
  again?: Sent;
}

/** The answer being written. */
interface Run {
  abort: AbortController;
  /** Its conversation, once there is one. */
  id: string;
  /** Resolves once the server took what was sent (true) or did not. */
  taken: Promise<boolean>;
  /** The person stopped it: nothing more of it is shown. Resolves to whether the server stopped it, if it said so. */
  stopping?: Promise<boolean | undefined>;
  settle: () => void;
}

export interface TurnContext {
  /** Left out once the person asked for the page not to be sent. */
  page?: string;
  record?: string;
}

let made = 0;
const key = () => `live-${++made}`;

const notice = (text: string, tone: Notice["tone"] = "info", more: Pick<Notice, "next" | "again"> = {}): Item => ({ kind: "notice", key: key(), text, tone, ...more });
const checkAgain = { next: "check" } as const;

/** A form as it arrives: its defaults, with what the server already filled in over them. */
function formItem(key: string, form: TaskWidget): FormItem {
  const defaults = form.steps.flatMap((s) => s.fields).filter((f) => f.default !== undefined && f.default !== null);
  const values = { ...Object.fromEntries(defaults.map((f) => [f.name, f.default])), ...form.values };
  return { kind: "form", key, form, values, step: 0, suggested: form.suggested ?? [], editing: false, errors: {} };
}

/** Adds a form to the list; one already there is replaced where it stands. */
function putForm(list: Item[], item: FormItem): Item[] {
  const at = list.findIndex((i) => i.kind === "form" && i.form.id === item.form.id);
  if (at < 0) list.push(item);
  else list[at] = { ...item, key: list[at]!.key };
  return list;
}

/** The answer is over: nothing is being written or looked at any more. folded: what to do with its steps. */
const finished = (list: Item[], trail: string, folded: boolean): Item[] =>
  list.map((i) => {
    if (i.kind === "answer") return i.live ? { ...i, live: false } : i;
    if (i.kind !== "steps" || i.key !== trail) return i;
    return { ...i, folded, steps: i.steps.map((s) => (s.state === "running" ? { ...s, state: "ended" as const } : s)) };
  });

/** A stored conversation: its messages, each answer's proposals after it; the notes for the model are left out. */
export function fromThread(t: Thread): Item[] {
  const items: Item[] = [];
  const messages = [...t.messages].sort((a: Message, b: Message) => a.seq - b.seq);
  // each proposal follows the answer to the person's message before it
  const starts = messages.filter((m, i) => m.role === "user" && messages[i - 1]?.role !== "user").map((m) => m.seq);
  const turnOf = (seq: number) => starts.filter((s) => s <= seq).at(-1) ?? -1;
  let turn = -1;
  const proposals = () => {
    for (const action of t.actions) {
      if (turnOf(action.turn_seq) === turn) items.push({ kind: "action", key: action.id, action, changed: action.state === "failed" && action.result_status === 412 });
    }
  };
  let questions: Question[] = [];
  let before: Message["role"] | undefined;
  for (const m of messages) {
    if (m.role === "user") {
      const text = m.origin === "choice" ? labelsOnly(m.content, questions) : m.content;
      const typed = m.origin === "typed";
      const last = items.at(-1);
      // what was chosen and what was typed with it are one bubble
      if (before === "user" && last?.kind === "user") items[items.length - 1] = { ...last, text: `${last.text}\n${text}`, typed: false };
      else {
        proposals();
        turn = m.seq;
        items.push({ kind: "user", key: m.id, text, typed });
      }
    } else if (m.role === "assistant") {
      if (m.steps?.length) {
        const steps = m.steps.map((s, n): Step => ({ id: `${m.id} ${n}`, label: s.label, state: s.state === "done" ? "done" : "ended" }));
        items.push({ kind: "steps", key: `${m.id}-steps`, steps, folded: true });
      }
      if (m.content || m.citations?.length) items.push({ kind: "answer", key: m.id, text: m.content, citations: m.citations ?? [] });
    } else if (m.role === "widget" && m.widget) {
      const w = m.widget;
      if (w.type === "ask") {
        questions = w.questions ?? [];
        items.push({ kind: "ask", key: m.id, ask: { ...w, id: m.id }, picked: [] });
      } else if (w.type === "handoff") items.push({ kind: "handoff", key: m.id, handoff: w });
      else if (w.type === "form") putForm(items, formItem(m.id, w));
    }
    before = m.role;
  }
  proposals();
  // next steps are offered only while nothing has followed them
  const end = messages.at(-1);
  if (end?.widget?.type === "next") items.push({ kind: "next", key: end.id, steps: end.widget.items });
  return items;
}

/** A row of a pairs field on which nothing was chosen yet: the server refuses it, so it is not sent. */
const emptyRow = (x: unknown) => typeof x === "object" && x !== null && "value" in x && !(x as { value: unknown }).value;

/** The values that are sent: every one that is filled in (the server reads one left out as empty). */
export const filled = (values: TaskValues): TaskValues =>
  Object.fromEntries(
    Object.entries(values)
      .map(([k, v]) => [k, Array.isArray(v) ? v.filter((x) => !emptyRow(x)) : v] as const)
      .filter(([, v]) => v !== "" && v !== undefined && v !== null && !(Array.isArray(v) && !v.length)),
  );

/** What a refusal before the answer started says, and what the person can do about it. */
function refusal(e: ApiError, again: Sent): Item {
  if (e.code === "conversation-too-long") return notice(sentence(e.detail), "info", { next: "new" });
  if (e.code === "action-waiting") return notice(sentence(e.detail), "info");
  if (e.status === 429 && e.retryAfter && e.retryAfter < 3600)
    return notice(`${sentence(e.detail)} Try again in ${e.retryAfter} second${e.retryAfter === 1 ? "" : "s"}.`, "info", { again });
  const said = sentence(e.detail) || errorText(e);
  // a limit that holds until tomorrow or next month: trying again changes nothing
  if (e.code === "assistant-budget" || e.status === 429 || e.status === 402) return notice(said);
  return e.status >= 500 ? notice(said, "danger", { again }) : notice(said, "warning");
}

/** Resolves to p, or to undefined after ms. */
function within<T>(p: Promise<T>, ms: number): Promise<T | undefined> {
  let timer: ReturnType<typeof setTimeout>;
  return Promise.race([p, new Promise<undefined>((done) => (timer = setTimeout(done, ms)))]).finally(() => clearTimeout(timer));
}

/** options with those of more that they lack. */
const joined = (options: AskOption[] | null | undefined, more: AskOption[]): AskOption[] => [...(options ?? []), ...more.filter((o) => !options?.some((x) => x.value === o.value))];

/** How many times the person sent something: an answer may be stored as two messages, what was chosen and what was typed. */
function turnsIn(t: Thread): number {
  const list = [...t.messages].sort((a, b) => a.seq - b.seq);
  return list.filter((m, i) => m.role === "user" && !(m.origin === "typed" && list[i - 1]?.role === "user" && list[i - 1]?.origin === "choice")).length;
}

/** Whether the stored conversation holds what was sent, when it held before turns until then. */
function arrived(t: Thread, turn: Turn, before: number): boolean {
  const mine = t.messages.filter((m) => m.role === "user").sort((a, b) => a.seq - b.seq);
  const last = mine.at(-1);
  if (!last) return false;
  if ("message" in turn) return last.content === turn.message.trim() && turnsIn(t) > before;
  if ("answer" in turn) return last.seq > (t.messages.find((m) => m.id === turn.answer.ask_id)?.seq ?? Infinity);
  const about = t.actions.find((a) => a.id === turn.repeat.action_id);
  return last.origin === "quoted" && last.seq > (about?.turn_seq ?? 0);
}

export function useChat(tid: string, onSecret: (secret: Once) => void) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const base = `/v1/tenants/${encodeURIComponent(tid)}/assistant`;
  const [items, setItems] = useState<Item[]>([]);
  const [streaming, setStreaming] = useState(false);
  const [confirming, setConfirming] = useState<string[]>([]);
  const conversation = useRef("");
  const stream = useRef<Run | null>(null);
  // how many turns the server's conversation is known to hold
  const turns = useRef(0);
  // counts the conversations shown: what arrives for an earlier one is dropped
  const shown = useRef(0);
  const sending = useRef(false);
  useEffect(() => () => stream.current?.abort.abort(), []);

  const add = (item: Item) => setItems((list) => [...list, item]);
  const patchAction = (id: string, change: Partial<Extract<Item, { kind: "action" }>>) =>
    setItems((list) => list.map((i) => (i.kind === "action" && i.action.id === id ? { ...i, ...change } : i)));

  function leave(id: string) {
    shown.current++;
    stream.current?.abort.abort();
    sending.current = false;
    turns.current = 0;
    setStreaming(false);
    conversation.current = id;
    setItems([]);
  }

  async function read(id: string): Promise<Thread> {
    return ep.client.get<Thread>(`${base}/conversations/${encodeURIComponent(id)}`);
  }

  async function open(c: Conversation) {
    leave(c.id);
    await reread();
  }

  /** Reads the conversation again; then says what is still missing, if anything. */
  async function reread(then?: string) {
    const at = shown.current;
    try {
      const thread = await read(conversation.current);
      if (at !== shown.current) return;
      turns.current = turnsIn(thread);
      const list = fromThread(thread);
      const last = list.at(-1);
      if (last?.kind === "user") list.push(notice(then ?? "There is no answer yet. The assistant may still be writing it.", "info", checkAgain));
      setItems(list);
    } catch (e) {
      if (at !== shown.current) return;
      setItems((list) => [...list.filter((i) => i.kind !== "notice"), notice(`The conversation could not be read. ${errorText(e)}`, "warning", checkAgain)]);
    }
  }

  /** The conversation to write into, made when there is none yet; "" when another one is shown by now. */
  async function started(at: number): Promise<string> {
    if (conversation.current) return conversation.current;
    const c = await ep.client.post<Conversation>(`${base}/conversations`);
    if (at !== shown.current) return "";
    return (conversation.current ||= c.id);
  }

  /** False when what was sent was not taken, so that the composer can have it back. */
  async function send(sent: Sent, context: TurnContext): Promise<boolean> {
    const { turn } = sent;
    if (sending.current) return false;
    sending.current = true;
    const at = shown.current;
    const mine = key();
    const abort = new AbortController();
    let tell!: (taken: boolean) => void;
    const taken = new Promise<boolean>((done) => (tell = done));
    setStreaming(true);
    // what was offered next goes, and an earlier refusal with it
    setItems((list) => [
      ...list.filter((i) => i.kind !== "notice" && i.kind !== "next").map((i) => (i.kind === "ask" && i.error ? { ...i, error: undefined } : i)),
      { kind: "user", key: mine, text: sent.shown, typed: sent.typed },
    ]);
    const current = () => at === shown.current;
    const drop = (why: Item) => setItems((list) => [...list.filter((i) => i.key !== mine), why]);
    // the answer being written, so that a declined one can be taken away
    const written: string[] = [];
    let answer = "";
    // the steps of this answer, and whether it failed: its steps then stay open
    const trail = key();
    let failed = false;
    let ended = false;
    const settled = (folded: boolean) => setItems((list) => finished(list, trail, folded));
    const run: Run = { abort, id: "", taken, settle: () => settled(false) };
    stream.current = run;
    let accepted = false;
    const on = (type: string, data: unknown) => {
      if (!current() || run.stopping) return;
      // the fields of whichever event this is
      const d = data as { id?: string; text?: string; name?: string; operation_id?: string; state?: string; label?: string; code?: string; detail?: string; retry?: boolean; items?: NextStep[] };
      if (type === "ask" || type === "action" || type === "handoff" || type === "form") setItems((list) => list.map((i) => (i.kind === "answer" && i.live ? { ...i, live: false } : i)));
      if (type === "text") {
        if (!answer) {
          const k = (answer = key());
          written.push(k);
          setItems((list) => [...list.map((i) => (i.key === trail && i.kind === "steps" ? { ...i, folded: true } : i)), { kind: "answer", key: k, text: "", citations: [], live: true }]);
        }
        const k = answer;
        setItems((list) => list.map((i) => (i.key === k && i.kind === "answer" ? { ...i, text: i.text + String(d.text) } : i)));
      } else if (type === "tool") {
        const step: Step = {
          id: `${d.name} ${d.operation_id ?? ""} ${d.label}`,
          label: d.label ?? "Checking",
          state: d.state === "running" ? "running" : !d.state || d.state === "done" ? "done" : "refused",
        };
        setItems((list) => {
          if (!list.some((i) => i.key === trail)) return [...list, { kind: "steps", key: trail, steps: [step], folded: false }];
          return list.map((i) => {
            if (i.key !== trail || i.kind !== "steps") return i;
            // the end of a step that was running takes its line
            const at = i.steps.findIndex((s) => s.state === "running" && s.id === step.id);
            return { ...i, steps: at < 0 ? [...i.steps, step] : i.steps.map((s, n) => (n === at ? step : s)) };
          });
        });
      } else if (type === "ask") {
        answer = "";
        add({ kind: "ask", key: d.id ?? key(), ask: data as Ask, picked: [] });
      } else if (type === "action") {
        answer = "";
        const action = data as Action;
        add({ kind: "action", key: action.id, action });
      } else if (type === "handoff") {
        answer = "";
        add({ kind: "handoff", key: d.id ?? key(), handoff: data as Handoff });
      } else if (type === "form") {
        answer = "";
        setItems((list) => putForm([...list], formItem(d.id ?? key(), data as TaskWidget)));
      } else if (type === "next") {
        offer(d.items ?? [], d.id);
      } else if (type === "citations") {
        const k = written.at(-1) ?? key();
        const citations = data as Citation[];
        setItems((list) =>
          list.some((i) => i.key === k) ? list.map((i) => (i.key === k && i.kind === "answer" ? { ...i, citations } : i)) : [...list, { kind: "answer", key: k, text: "", citations }],
        );
      } else if (type === "error") {
        failed = true;
        const declined = d.code === "declined";
        if (declined) {
          answer = "";
          const gone = new Set(written);
          setItems((list) => list.filter((i) => !gone.has(i.key)));
        }
        settled(false);
        const said = String(d.detail ?? "The assistant could not answer.");
        add(declined ? notice(said) : notice(said, "danger", d.retry ? { again: sent } : {}));
      } else if (type === "done") {
        ended = true;
        if (!failed) settled(true);
      }
    };
    try {
      if (!(run.id = await started(at))) return true;
      const res = await ep.client.request<Response>("POST", `${base}/conversations/${encodeURIComponent(run.id)}/turns`, {
        body: { ...turn, page: context.page, record: context.record },
        stream: true,
        signal: abort.signal,
      });
      accepted = true;
      tell(true);
      if (current()) turns.current++;
      if (res.body) await readEvents(res.body, on);
      if (!ended) throw new Error("the stream ended early");
      return true;
    } catch (e) {
      tell(false);
      if (!current()) return true;
      if ((run.stopping || abort.signal.aborted) && !(e instanceof ApiError && e.status !== 0)) {
        const stopped = await run.stopping;
        if (!current()) return true;
        // it was over before it could be stopped: the conversation has all of it
        if (stopped === false) await reread();
        else {
          settled(false);
          add(notice("You stopped this answer.", "warning", stopped || !run.id ? {} : { next: "stopped" }));
        }
        return true;
      }
      if (e instanceof ApiError && e.status !== 0) {
        // refused before anything started: the message was not stored
        if (e.code.startsWith("assistant-")) void qc.invalidateQueries({ queryKey: ["assistant", tid] });
        if ("answer" in turn && (e.status === 422 || e.code === "question-answered" || e.code === "not-found")) {
          if (e.status === 422) {
            // shown at the question, which is still to be answered
            const id = turn.answer.ask_id;
            setItems((list) => list.filter((i) => i.key !== mine).map((i) => (i.kind === "ask" && i.ask.id === id ? { ...i, error: sentence(e.detail) } : i)));
          } else {
            // what became of the question the conversation says
            await reread();
            if (current()) add(notice(sentence(e.detail), "warning"));
          }
          return false;
        }
        if (e.code === "not-found" && !("repeat" in turn)) {
          conversation.current = "";
          // nothing of it is left to act on
          setItems([notice("This conversation no longer exists. Send your message again to start a new one.", "warning")]);
        } else drop(refusal(e, sent));
        return false;
      }
      if (!conversation.current) {
        drop(notice(errorText(e), "danger", { again: sent }));
        return false;
      }
      // the connection dropped: the turn goes on at the server, which says what became of it
      try {
        const thread = await read(conversation.current);
        if (!current()) return true;
        const stored = fromThread(thread);
        const took = accepted || arrived(thread, turn, turns.current);
        turns.current = turnsIn(thread);
        if (took && stored.at(-1)?.kind === "user") stored.push(notice("The connection dropped before the answer arrived. The assistant finishes it on the server.", "warning", checkAgain));
        if (!took) stored.push(notice("The connection dropped and your message did not arrive. Send it again.", "warning", { again: sent }));
        setItems(stored);
        return took;
      } catch {
        if (current()) {
          settled(false);
          add(notice("The connection dropped. The conversation could not be read again.", "warning", checkAgain));
        }
        return true;
      }
    } finally {
      tell(false);
      if (current()) {
        sending.current = false;
        setStreaming(false);
        void qc.invalidateQueries({ queryKey: ["assistant", tid] });
      }
    }
  }

  /**
   * Stop: nothing more is shown at once, and the server ends the answer. Until it has, the next message is not sent: it
   * would be refused. A message on its way is stopped once the server took it.
   */
  function stop() {
    const run = stream.current;
    if (!sending.current || !run || run.stopping) return;
    run.settle();
    run.stopping = (async () => {
      const taken = await within(run.taken, 3000);
      let stopped: boolean | undefined;
      if (taken !== false && run.id) {
        try {
          stopped = (await within(ep.client.post<{ stopped: boolean }>(`${base}/conversations/${encodeURIComponent(run.id)}/turn:stop`), 10_000))?.stopped;
        } catch {
          // not known: the notice offers to look
        }
      }
      run.abort.abort();
      // one that the server did not have yet may still arrive
      return taken ? stopped : undefined;
    })();
  }

  /** Shows what is offered next, last, in place of what was offered before. */
  function offer(steps: NextStep[], id?: string) {
    if (!steps.length) return;
    const item: Item = { kind: "next", key: id ?? key(), steps: steps.slice(0, 3) };
    setItems((list) => [...list.filter((i) => i.kind !== "next"), item]);
  }

  function settle(o: Outcome) {
    const changed = o.status === 412;
    const refused = o.status < 200 || o.status > 299;
    patchAction(o.action.id, {
      action: o.action,
      changed,
      note: changed ? "The record changed since this was proposed." : refused ? sentence(o.problem?.detail || o.problem?.title || "the change was not made") : undefined,
    });
    if (!refused && o.next?.length) offer(o.next);
    // handed to the dialog, and kept nowhere else
    const once = refused ? null : oneTimeValues(o.action.operation_id, o.action.card.title, o.body);
    if (once) onSecret(once);
  }

  /** Runs one of the confirmation requests for the proposals ids, once at a time. */
  async function decide(ids: string[], run: () => Promise<void>) {
    const at = shown.current;
    setConfirming((c) => [...c, ...ids]);
    ids.forEach((id) => patchAction(id, { note: undefined }));
    try {
      await run();
    } catch (e) {
      if (at !== shown.current) return;
      const code = e instanceof ApiError ? e.code : "";
      if (code === "action-expired") {
        setItems((list) => list.map((i) => (i.kind === "action" && ids.includes(i.action.id) ? { ...i, action: { ...i.action, state: "expired" } } : i)));
      } else if (code === "action-decided" || code === "action-tampered" || (e instanceof ApiError && e.status === 0)) {
        // what happened is not known here: the conversation says
        await reread();
        if (at === shown.current) add(notice(e instanceof ApiError && e.status === 0 ? "The reply was lost. The cards show what was done." : sentence((e as ApiError).detail), "warning"));
      } else {
        ids.forEach((id) => patchAction(id, { note: e instanceof ApiError ? sentence(e.detail) || errorText(e) : errorText(e) }));
      }
    } finally {
      setConfirming((c) => c.filter((id) => !ids.includes(id)));
    }
  }

  // the page behind shows what changed
  const changedData = () => void qc.invalidateQueries();

  const confirm = (id: string, typed?: string) =>
    decide([id], async () => {
      // not a react-query mutation: its cache would keep the reply
      settle(await ep.client.post<Outcome>(`${base}/actions/${encodeURIComponent(id)}:confirm`, typed === undefined ? undefined : { typed }));
      changedData();
    });

  const confirmAll = (ids: string[]) =>
    decide(ids, async () => {
      const r = await ep.client.post<{ results: Outcome[]; complete: boolean }>(`${base}/actions:confirm`, { ids });
      r.results.forEach(settle);
      changedData();
      if (!r.complete) {
        await reread();
        add(notice("Not every change was tried. The cards show what was done.", "warning"));
      }
    });

  const cancel = (id: string) =>
    decide([id], async () => {
      const action = await ep.client.post<Action>(`${base}/actions/${encodeURIComponent(id)}:cancel`);
      patchAction(id, { action });
    });

  const patchItem = <K extends "ask" | "form">(of: string, kind: K, change: Partial<Extract<Item, { kind: K }>>) =>
    setItems((list) => list.map((i) => (i.kind === kind && i.key === of ? ({ ...i, ...change } as Item) : i)));

  /** The records of a source that match q, as the person may read them. */
  async function search(source: string | undefined, arg: string | undefined, q: string): Promise<AskOption[]> {
    const query = new URLSearchParams({ source: source ?? "", ...(arg ? { arg } : {}), ...(q ? { q } : {}) });
    return (await ep.client.get<{ items: AskOption[] }>(`${base}/conversations/${encodeURIComponent(conversation.current)}/options?${query}`)).items;
  }

  /** Adds what a search finds to question n of an ask. */
  async function searchAsk(item: Extract<Item, { kind: "ask" }>, n: number, q: string) {
    const about = item.ask.questions?.[n];
    const found = await search(about?.source, about?.source_arg, q);
    setItems((list) =>
      list.map((i) => (i.kind === "ask" && i.key === item.key ? { ...i, ask: { ...i.ask, questions: i.ask.questions?.map((x, at) => (at === n ? { ...x, options: joined(x.options, found) } : x)) } } : i)),
    );
  }

  /** Adds what a search finds to a form's field; with parent, the choices that this value of another field brings. */
  async function searchForm(item: FormItem, field: TaskField, q: string, parent?: string) {
    const found = await search(field.source, parent ?? field.source_arg, q);
    const add = (f: TaskField): TaskField => (f.name !== field.name ? f : parent ? { ...f, options_by: { ...f.options_by, [parent]: found } } : { ...f, options: joined(f.options, found) });
    setItems((list) =>
      list.map((i) => (i.kind === "form" && i.key === item.key ? { ...i, form: { ...i.form, steps: i.form.steps.map((s) => ({ ...s, fields: s.fields.map(add) })) } } : i)),
    );
  }

  const tasks = () => `${base}/conversations/${encodeURIComponent(conversation.current)}/tasks`;

  /** Opens a task's form without asking the model: what a task card and a next step do. */
  async function startTask(task: string) {
    if (sending.current) return;
    sending.current = true;
    const at = shown.current;
    setItems((list) => list.filter((i) => i.kind !== "notice"));
    try {
      if (!(await started(at))) return;
      const form = await ep.client.post<TaskWidget>(tasks(), { task });
      if (at !== shown.current) return;
      setItems((list) => putForm(list.filter((i) => i.kind !== "next"), { ...formItem(form.id, form), focus: true }));
    } catch (e) {
      if (at === shown.current) add(notice(e instanceof ApiError ? sentence(e.detail) || errorText(e) : errorText(e), "warning"));
    } finally {
      if (at === shown.current) sending.current = false;
    }
  }

  /** What a request about a form was refused for, at its fields where the server names them. */
  function refusedForm(item: FormItem, e: unknown) {
    const errors = (e instanceof ApiError && e.fields) || {};
    const names = item.form.steps.map((s) => s.fields.map((f) => f.name));
    const at = names.findIndex((step) => step.some((n) => n in errors));
    // what is said about no field of this form is said on the card
    const placed = at >= 0 && Object.keys(errors).every((n) => names.some((step) => step.includes(n)));
    const said = e instanceof ApiError ? sentence(e.detail) || errorText(e) : errorText(e);
    patchItem(item.key, "form", { busy: false, errors, editing: true, note: placed ? undefined : said, ...(at >= 0 ? { step: at } : {}) });
  }

  /** Sends a form: the server makes a proposal of it, which is confirmed on its card. Nothing is changed here. */
  async function submitTask(item: FormItem) {
    const at = shown.current;
    patchItem(item.key, "form", { busy: true, errors: {}, note: undefined });
    try {
      const out = await ep.client.post<{ action: Action; form: TaskWidget }>(`${tasks()}/${encodeURIComponent(item.form.id)}:submit`, { values: filled(item.values) });
      if (at !== shown.current) return;
      patchItem(item.key, "form", { busy: false, editing: false, form: out.form });
      add({ kind: "action", key: out.action.id, action: out.action });
    } catch (e) {
      if (at === shown.current) refusedForm(item, e);
    }
  }

  /** Back to the fields: a proposal still waiting is cancelled, and the next Continue makes a new one. */
  async function editTask(item: FormItem, waiting?: string) {
    if (waiting) {
      const at = shown.current;
      patchItem(item.key, "form", { busy: true });
      try {
        const action = await ep.client.post<Action>(`${base}/actions/${encodeURIComponent(waiting)}:cancel`);
        if (at !== shown.current) return;
        patchAction(waiting, { action });
      } catch (e) {
        // decided meanwhile: the conversation says how
        if (at !== shown.current) return;
        await reread();
        if (at === shown.current) add(notice(e instanceof ApiError ? sentence(e.detail) || errorText(e) : errorText(e), "warning"));
        return;
      }
    }
    patchItem(item.key, "form", { busy: false, editing: true, step: 0, focus: true });
  }

  async function cancelTask(item: FormItem) {
    const at = shown.current;
    patchItem(item.key, "form", { busy: true, note: undefined });
    try {
      const form = await ep.client.post<TaskWidget>(`${tasks()}/${encodeURIComponent(item.form.id)}:cancel`);
      if (at === shown.current) patchItem(item.key, "form", { busy: false, editing: false, form });
    } catch (e) {
      if (at === shown.current) refusedForm(item, e);
    }
  }

  return {
    base,
    items,
    streaming,
    confirming,
    send,
    stop,
    searchAsk,
    searchForm,
    check: () => void reread(),
    checkStopped: () => void reread("There is no answer yet. The assistant may still finish it on the server."),
    open,
    fresh: () => leave(""),
    current: () => conversation.current,
    confirm,
    confirmAll,
    cancel,
    patchItem,
    startTask,
    submitTask,
    editTask,
    cancelTask,
  };
}
