// SPDX-License-Identifier: Apache-2.0
// One conversation as the panel shows it: sending a message and reading the answer as it arrives, confirming and
// cancelling proposals, and reading the conversation again when the stream drops. The server keeps the truth; what a
// confirmation answers is never kept here beyond the shown-once dialog.
import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { oneTimeValues } from "./oneTime";
import { readEvents } from "./stream";
import type { Action, Citation, Conversation, Handoff, Message, Outcome, Thread } from "./types";
import { useApp } from "../app/context";
import { ApiError } from "../lib/api";
import { errorText, sentence } from "../lib/errors";
import type { Once } from "../ui/OnceDialog";

export type Item =
  | { kind: "user"; key: string; text: string }
  | { kind: "answer"; key: string; text: string; citations: Citation[] }
  | { kind: "action"; key: string; action: Action; note?: string; changed?: boolean }
  | { kind: "ask"; key: string; question: string; choices: string[] }
  | { kind: "handoff"; key: string; handoff: Handoff }
  | { kind: "notice"; key: string; text: string; next?: "check" | "new" };

export interface TurnContext {
  page: string;
  record?: string;
}

let made = 0;
const key = () => `live-${++made}`;

const notice = (text: string, next?: "check" | "new"): Item => ({ kind: "notice", key: key(), text, next });

/** A stored conversation: its messages, each answer's proposals after it; the notes for the model are left out. */
export function fromThread(t: Thread): Item[] {
  const items: Item[] = [];
  let turn: number | null = null;
  const proposals = () => {
    for (const action of t.actions) {
      if (action.turn_seq === turn) items.push({ kind: "action", key: action.id, action, changed: action.state === "failed" && action.result_status === 412 });
    }
  };
  for (const m of [...t.messages].sort((a: Message, b: Message) => a.seq - b.seq)) {
    if (m.role === "user") {
      proposals();
      turn = m.seq;
      items.push({ kind: "user", key: m.id, text: m.content });
    } else if (m.role === "assistant") {
      items.push({ kind: "answer", key: m.id, text: m.content, citations: m.citations ?? [] });
    }
  }
  proposals();
  return items;
}

/** What a refusal before the answer started says, and what the person can do about it. */
function refusal(e: ApiError): Item {
  if (e.code === "conversation-too-long") return notice(sentence(e.detail), "new");
  if (e.status === 429 && e.retryAfter && e.retryAfter < 3600) return notice(`${sentence(e.detail)} Try again in ${e.retryAfter} second${e.retryAfter === 1 ? "" : "s"}.`);
  return notice(sentence(e.detail) || errorText(e));
}

export function useChat(tid: string, onSecret: (secret: Once) => void) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const base = `/v1/tenants/${encodeURIComponent(tid)}/assistant`;
  const [items, setItems] = useState<Item[]>([]);
  const [streaming, setStreaming] = useState(false);
  const [activity, setActivity] = useState("");
  const [confirming, setConfirming] = useState<string[]>([]);
  const conversation = useRef("");
  const stream = useRef<AbortController | null>(null);
  // counts the conversations shown: what arrives for an earlier one is dropped
  const shown = useRef(0);
  const sending = useRef(false);
  useEffect(() => () => stream.current?.abort(), []);

  const add = (item: Item) => setItems((list) => [...list, item]);
  const patchAction = (id: string, change: Partial<Extract<Item, { kind: "action" }>>) =>
    setItems((list) => list.map((i) => (i.kind === "action" && i.action.id === id ? { ...i, ...change } : i)));

  function leave(id: string) {
    shown.current++;
    stream.current?.abort();
    sending.current = false;
    setStreaming(false);
    setActivity("");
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
      const list = fromThread(await read(conversation.current));
      if (at !== shown.current) return;
      const last = list.at(-1);
      if (last?.kind === "user") list.push(notice(then ?? "There is no answer yet. The assistant may still be writing it.", "check"));
      setItems(list);
    } catch (e) {
      if (at !== shown.current) return;
      setItems((list) => [...list.filter((i) => i.kind !== "notice"), notice(`The conversation could not be read. ${errorText(e)}`, "check")]);
    }
  }

  /** False when the message was not taken, so that the composer can have it back. */
  async function send(message: string, context: TurnContext): Promise<boolean> {
    if (sending.current) return false;
    sending.current = true;
    const at = shown.current;
    const mine = key();
    const abort = new AbortController();
    stream.current = abort;
    setStreaming(true);
    setItems((list) => [...list.filter((i) => i.kind !== "notice"), { kind: "user", key: mine, text: message }]);
    const current = () => at === shown.current;
    const drop = (why: Item) => setItems((list) => [...list.filter((i) => i.key !== mine), why]);
    // the answer being written, so that a declined one can be taken away
    const written: string[] = [];
    let answer = "";
    let ended = false;
    const on = (type: string, data: unknown) => {
      if (!current()) return;
      // the fields of whichever event this is
      const d = data as { text?: string; label?: string; code?: string; detail?: string; question?: string; choices?: string[] };
      if (type !== "tool") setActivity("");
      if (type === "text") {
        if (!answer) {
          const k = (answer = key());
          written.push(k);
          add({ kind: "answer", key: k, text: "", citations: [] });
        }
        const k = answer;
        setItems((list) => list.map((i) => (i.key === k && i.kind === "answer" ? { ...i, text: i.text + String(d.text) } : i)));
      } else if (type === "tool") {
        setActivity(d.label ?? "");
      } else if (type === "ask") {
        answer = "";
        add({ kind: "ask", key: key(), question: d.question ?? "", choices: d.choices ?? [] });
      } else if (type === "action") {
        answer = "";
        const action = data as Action;
        add({ kind: "action", key: action.id, action });
      } else if (type === "handoff") {
        answer = "";
        add({ kind: "handoff", key: key(), handoff: data as Handoff });
      } else if (type === "citations") {
        const k = written.at(-1) ?? key();
        const citations = data as Citation[];
        setItems((list) =>
          list.some((i) => i.key === k) ? list.map((i) => (i.key === k && i.kind === "answer" ? { ...i, citations } : i)) : [...list, { kind: "answer", key: k, text: "", citations }],
        );
      } else if (type === "error") {
        if (d.code === "declined") {
          answer = "";
          const gone = new Set(written);
          setItems((list) => list.filter((i) => !gone.has(i.key)));
        }
        add(notice(String(d.detail ?? "The assistant could not answer.")));
      } else if (type === "done") {
        ended = true;
      }
    };
    try {
      if (!conversation.current) {
        const c = await ep.client.post<Conversation>(`${base}/conversations`);
        if (!current()) return true;
        conversation.current = c.id;
      }
      const res = await ep.client.request<Response>("POST", `${base}/conversations/${encodeURIComponent(conversation.current)}/turns`, {
        body: { message, page: context.page, record: context.record },
        stream: true,
        signal: abort.signal,
      });
      if (res.body) await readEvents(res.body, on);
      if (!ended) throw new Error("the stream ended early");
      return true;
    } catch (e) {
      if (!current()) return true;
      if (abort.signal.aborted) {
        add(notice("Stopped. The assistant may still finish the answer.", conversation.current ? "check" : undefined));
        return true;
      }
      if (e instanceof ApiError && e.status !== 0) {
        // refused before anything started: the message was not stored
        if (e.code === "not-found") {
          conversation.current = "";
          drop(notice("This conversation no longer exists. Send your message again to start a new one."));
        } else drop(refusal(e));
        if (e.code.startsWith("assistant-")) void qc.invalidateQueries({ queryKey: ["assistant", tid] });
        return false;
      }
      if (!conversation.current) {
        drop(notice(errorText(e)));
        return false;
      }
      // the connection dropped: the turn goes on at the server, which says what became of it
      try {
        const thread = await read(conversation.current);
        if (!current()) return true;
        const stored = fromThread(thread);
        const sent = thread.messages.filter((m) => m.role === "user").at(-1)?.content === message.trim();
        if (stored.at(-1)?.kind === "user") stored.push(notice("The connection dropped before the answer arrived. The assistant finishes it on the server.", "check"));
        if (!sent) stored.push(notice("The connection dropped and your message did not arrive. Send it again."));
        setItems(stored);
        return sent;
      } catch {
        if (current()) add(notice("The connection dropped. The conversation could not be read again.", "check"));
        return true;
      }
    } finally {
      if (current()) {
        sending.current = false;
        setStreaming(false);
        setActivity("");
        void qc.invalidateQueries({ queryKey: ["assistant", tid] });
      }
    }
  }

  function settle(o: Outcome) {
    const changed = o.status === 412;
    const refused = o.status < 200 || o.status > 299;
    patchAction(o.action.id, {
      action: o.action,
      changed,
      note: changed ? "The record changed since this was proposed." : refused ? sentence(o.problem?.detail || o.problem?.title || "the change was not made") : undefined,
    });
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
        if (at === shown.current) add(notice(e instanceof ApiError && e.status === 0 ? "The reply was lost. The cards show what was done." : sentence((e as ApiError).detail)));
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
        add(notice("Not every change was tried. The cards show what was done."));
      }
    });

  const cancel = (id: string) =>
    decide([id], async () => {
      const action = await ep.client.post<Action>(`${base}/actions/${encodeURIComponent(id)}:cancel`);
      patchAction(id, { action });
    });

  return {
    base,
    items,
    streaming,
    activity,
    confirming,
    send,
    stop: () => stream.current?.abort(),
    check: () => void reread(),
    open,
    fresh: () => leave(""),
    current: () => conversation.current,
    confirm,
    confirmAll,
    cancel,
  };
}
