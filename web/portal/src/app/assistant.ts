// SPDX-License-Identifier: Apache-2.0
// What the portal knows of the in-product assistant outside its panel: whether it is on in an organisation, and how to
// open it. The panel itself (src/assistant) is loaded only once somebody opens it.
import { useSyncExternalStore } from "react";
import { queryOptions } from "@tanstack/react-query";
import type { Endpoints } from "../lib/endpoints";

/** GET /v1/assistant?tenant= */
export interface Availability {
  enabled: boolean;
  reason?: "installation" | "unavailable" | "plan" | "organisation" | "inactive";
  /** The operator's sentence about where answers come from. */
  label?: string;
  level?: "answers" | "read" | "all";
  /** Left out when none is left. */
  turns_left_today?: number;
  max_message_chars?: number;
  /** For owners and admins only. */
  organisation?: { setting: "on" | "off" | "default"; can_change: boolean; month_tokens: number; month_token_limit: number | null };
}

export const availability = (ep: Endpoints, tid: string) =>
  queryOptions({
    // not under ["tenant", tid]: where the installation has no assistant, nothing asks again
    queryKey: ["assistant", tid] as const,
    queryFn: () => ep.client.get<Availability>(`/v1/assistant?tenant=${encodeURIComponent(tid)}`),
    staleTime: (q) => (q.state.data?.reason === "installation" ? Infinity : 60_000),
  });

type Open = (draft?: string) => void;

let opener: Open | undefined;
const listeners = new Set<() => void>();
const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};
const publish = (next: Open | undefined) => {
  opener = next;
  listeners.forEach((l) => l());
};

/** Says how the assistant is opened while it is on; returns the way to take that back. */
export function offerAssistant(open: Open): () => void {
  publish(open);
  return () => {
    if (opener === open) publish(undefined);
  };
}

/** Opens the assistant with a question typed in; undefined where there is none. */
export const useAssistantOpener = () => useSyncExternalStore(subscribe, () => opener);
