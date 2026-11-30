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
  role: "user" | "assistant" | "tool" | "outcome";
  content: string;
  citations: Citation[] | null;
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
}

export interface Handoff {
  kind: "page" | "app";
  page?: string;
  url?: string;
  label: string;
  fields?: Record<string, string>;
}
