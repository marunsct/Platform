// SPDX-License-Identifier: Apache-2.0
// The assistant's records and events, as api/openapi.yaml describes them.

export interface Conversation {
  id: string;
  title: string;
  created_at: string;
  updated_at: string;
  expires_at: string;
}

export interface Citation {
  id: string;
  title: string;
  path: string;
  url?: string;
}

export interface Message {
  id: string;
  seq: number;
  role: "user" | "assistant" | "tool" | "outcome" | "widget";
  content: string;
  citations: Citation[] | null;
  /** A user message: typed, what was chosen among a question's options, or a quoted proposal. */
  origin?: "typed" | "choice" | "quoted";
  /** A widget message: what the panel drew besides text. */
  widget?: Widget;
  /** An answer: what it checked. */
  steps?: { label: string; state: "done" | "failed" }[];
}

/** What a proposal does, written by the server; only reason is the model's. */
export interface Card {
  title: string;
  summary: string;
  operation_id: string;
  class: "change" | "sensitive";
  method: string;
  path: string;
  body?: unknown;
  targets?: string[];
  reason?: string;
  tainted: boolean;
  warning?: string;
  /** What the person types to confirm a sensitive proposal. */
  confirm?: string;
  /** The request's values, labelled by the server. */
  facts?: { label: string; value: string }[];
  /** The confirm button's verb; absent for Confirm. */
  action?: string;
  /** Where the result is seen. */
  page?: string;
  page_title?: string;
  /** The task form the proposal came from. */
  form_id?: string;
  task?: string;
}

export type ActionState = "proposed" | "executing" | "done" | "failed" | "cancelled" | "expired" | "refused";

export interface Action {
  id: string;
  turn_seq: number;
  operation_id: string;
  class: "change" | "sensitive";
  card: Card;
  state: ActionState;
  expires_at: string;
  result_status?: number;
}

export interface Thread {
  conversation: Conversation;
  messages: Message[];
  actions: Action[];
}

/** The answer to a confirmation. body may hold a one-time value: show it, and keep nothing of it. */
export interface Outcome {
  action: Action;
  status: number;
  body: unknown;
  problem: { type?: string; title?: string; detail?: string } | null;
  next?: NextStep[];
}

export interface Handoff {
  id?: string;
  kind: "page" | "app";
  page?: string;
  url?: string;
  label: string;
  fields?: Record<string, string>;
  why?: "secret" | "operator" | "level" | "class";
  /** The page fills its form from the link. */
  prefill?: boolean;
}

export interface AskOption {
  value: string;
  label: string;
  description?: string;
}

export interface Question {
  header: string;
  question: string;
  kind: "one" | "many" | "text";
  options: AskOption[] | null;
  source?: string;
  source_arg?: string;
  /** The source has more than the options: it can be searched. */
  more?: boolean;
  format?: "text" | "email";
}

/** A question card. questions is absent only from an older server, which sends one question and its choices. */
export interface Ask {
  id?: string;
  questions?: Question[];
  question?: string;
  choices?: string[];
}

/** What a question is answered with: one list of values for each question, and what was typed instead. */
export interface Answer {
  ask_id: string;
  values: string[][];
  other: string | null;
}

/** One turn's body: what was typed, an answer, or "propose it again". The server writes the person's message of the last two. */
export type Turn = { message: string } | { answer: Answer } | { repeat: { action_id: string } };

export interface NextStep {
  kind: "task" | "page";
  id: string;
  label: string;
}

export interface TaskField {
  name: string;
  label: string;
  help?: string;
  kind: "text" | "email" | "number" | "date" | "switch" | "one" | "many" | "pairs";
  required?: boolean;
  options?: AskOption[];
  /** The options that depend on another choice, by that choice's value. */
  options_by?: Record<string, AskOption[]>;
  /** A one field: the field whose value picks the options out of options_by. */
  depends?: string;
  /** A pairs field: what the second choice is called. */
  then_label?: string;
  source?: string;
  source_arg?: string;
  /** The source has more than the options: it can be searched. */
  more?: boolean;
  default?: unknown;
  max_length?: number;
  min?: number;
  max?: number;
}

/** A pairs field's value is a list of these. */
export interface Pair {
  value: string;
  then: string;
}

export type TaskValues = Record<string, unknown>;

/** A task's form, written by the server. */
export interface TaskWidget {
  id: string;
  task: string;
  title: string;
  description?: string;
  origin?: "person" | "assistant";
  steps: { title: string; fields: TaskField[] }[];
  values?: TaskValues;
  /** The fields the assistant filled in. */
  suggested?: string[];
  /** What the assistant looked for in a field where it matched no single option. */
  search?: Record<string, string>;
  state: "open" | "proposed" | "cancelled";
  action_id?: string;
}

export type Widget =
  | (Ask & { type: "ask" })
  | (Handoff & { type: "handoff" })
  | { type: "next"; id: string; items: NextStep[] }
  | (TaskWidget & { type: "form" });
