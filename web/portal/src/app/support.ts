// SPDX-License-Identifier: Apache-2.0
// An operator's support access to one tenant, as the operator sees it.
import { useEffect, useRef } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useApp } from "./context";
import { keys, useMe } from "./queries";
import { errorText } from "./states";
import { useToast } from "../ui";

/** "14:30", with the date when that is not today. */
export function until(iso: string): string {
  const at = new Date(iso);
  const time = at.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
  return at.toDateString() === new Date().toDateString() ? time : `${time} on ${at.toLocaleDateString(undefined, { month: "short", day: "numeric" })}`;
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
    onSuccess: () => toast.success("Support access ended"),
    onError: (e) => toast.error("Couldn't end the support access", errorText(e)),
    onSettled: () => qc.invalidateQueries({ queryKey: keys.operatorSupport(tid) }),
  });
}
