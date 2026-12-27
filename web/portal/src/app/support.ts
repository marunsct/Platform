// SPDX-License-Identifier: Apache-2.0
// Support access to one tenant (spec §5.3), as its owners see it and as the operator does.
import { useEffect, useRef } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useApp } from "./context";
import { optimisticList } from "./optimistic";
import { keys, useMe } from "./queries";
import { errorText } from "./states";
import type { SupportAccess, SupportDecision } from "../lib/types";
import { useToast } from "../ui";
import { locale } from "../i18n";

/** "1 hour 30 minutes". */
export function spoken(minutes: number): string {
  const part = (n: number, unit: string) => (n ? `${n} ${unit}${n === 1 ? "" : "s"}` : "");
  return [part(Math.floor(minutes / 60), "hour"), part(minutes % 60, "minute")].filter(Boolean).join(" ");
}

const decided: Record<SupportDecision, string> = { approve: "Support access approved", deny: "Support access denied", revoke: "Support access revoked" };

const after: Record<SupportDecision, SupportAccess["state"]> = { approve: "active", deny: "denied", revoke: "revoked" };

/** An owner's answer to a support access request. */
export function useSupportDecision(tid: string) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: ({ id, action }: { id: string; action: SupportDecision }) => ep.decideSupport(tid, id, action),
    // shown at once; the server's record, with who answered, follows
    onMutate: ({ id, action }) =>
      optimisticList<SupportAccess>(qc, keys.supportAccess(tid), {
        update: (a) =>
          a.id !== id
            ? a
            : { ...a, state: after[action], expires_at: action === "approve" ? new Date(Date.now() + a.duration_minutes * 60_000).toISOString() : a.expires_at },
      }),
    onSuccess: (_, { action }) => toast.success(decided[action]),
    onError: (e, _v, rollback) => {
      rollback?.();
      toast.error("Couldn't answer the request", errorText(e));
    },
    // also after a refusal: the request may have lapsed or been withdrawn meanwhile
    onSettled: () => qc.invalidateQueries({ queryKey: keys.supportAccess(tid) }),
  });
}

/** "14:30", with the date when that is not today. */
export function until(iso: string): string {
  const at = new Date(iso);
  const time = at.toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit" });
  return at.toDateString() === new Date().toDateString() ? time : `${time} on ${at.toLocaleDateString(locale, { month: "short", day: "numeric" })}`;
}

/**
 * The signed-in operator's own requests for this tenant, newest first, with the one that gives access now and the one
 * still waiting. It is looked at again while there is either, so that an approval, a revocation or the end of the
 * window shows without a reload; the tenant's pages are then fetched anew, dropping what may no longer be shown.
 */
export function useOperatorSupport(tid: string) {
  const { ep } = useApp();
  const me = useMe().data?.user.id;
  const qc = useQueryClient();
  const query = useQuery({
    queryKey: keys.operatorSupport(tid),
    queryFn: () => ep.operatorSupport(tid),
    refetchInterval: (q) => (q.state.data?.some((a) => a.operator_id === me && (a.state === "active" || a.state === "pending")) ? 15_000 : false),
  });
  const mine = query.data?.filter((a) => a.operator_id === me) ?? [];
  const active = mine.find((a) => a.state === "active" && Date.parse(a.expires_at!) > Date.now());
  const pending = mine.find((a) => a.state === "pending");
  const ends = active?.expires_at;
  useEffect(() => {
    if (!ends) return;
    const timer = setTimeout(() => void qc.invalidateQueries({ queryKey: keys.operatorSupport(tid) }), Math.max(0, Date.parse(ends) - Date.now()) + 500);
    return () => clearTimeout(timer);
  }, [ends, tid, qc]);
  const seen = useRef<{ tid: string; id: string } | null>(null);
  useEffect(() => {
    if (!query.data) return;
    const now = { tid, id: active?.id ?? "" };
    // everything under the tenant's record (members, grants and so on), not the record, which operators always see
    if (seen.current?.tid === tid && seen.current.id !== now.id) {
      void qc.resetQueries({ queryKey: keys.tenant(tid), predicate: (q) => q.queryKey.length > keys.tenant(tid).length });
    }
    seen.current = now;
  }, [query.data, active?.id, tid, qc]);
  return { query, mine, active, pending };
}

/** Ends the operator's own access, or withdraws a request that is still waiting. */
export function useEndSupport(tid: string) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: (id: string) => ep.endSupport(tid, id),
    // A waiting request is withdrawn on the screen at once. Access that is running is not: it is the operator's own
    // access, and the organisation's pages must be read again only after the server has ended it.
    onMutate: async (id) => {
      const withdrawn = qc.getQueryData<SupportAccess[]>(keys.operatorSupport(tid))?.find((a) => a.id === id)?.state === "pending";
      const rollback = withdrawn ? await optimisticList<SupportAccess>(qc, keys.operatorSupport(tid), { update: (a) => (a.id === id ? { ...a, state: "ended" } : a) }) : undefined;
      return { withdrawn, rollback };
    },
    onSuccess: (_, _id, context) => toast.success(context?.withdrawn ? "Request withdrawn" : "Support access ended"),
    onError: (e, _id, context) => {
      context?.rollback?.();
      toast.error("Couldn't end the support access", errorText(e));
    },
    onSettled: () => qc.invalidateQueries({ queryKey: keys.operatorSupport(tid) }),
  });
}
