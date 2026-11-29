// SPDX-License-Identifier: Apache-2.0
// A chain of the audit log as a filtered list: an organisation's own (pages/Audit.tsx) and the installation's
// (operator/Audit.tsx).
import { useState } from "react";
import { useInfiniteQuery, useMutation, type QueryKey } from "@tanstack/react-query";
import { ChevronRight, ScrollText, Search } from "lucide-react";
import { ApiError } from "../lib/api";
import type { AuditEvent, AuditFilter, AuditPage, AuditVerification } from "../lib/types";
import { Badge, Button, EmptyState, Input, Table, Td, Th, THead, Tr, useToast, cx } from "../ui";
import { ErrorState, Forbidden, LoadingRows, errorText } from "./states";
import { useDebounced } from "./useDebounced";

/** The server's from and to for two chosen days, in the viewer's own time zone; the last day is included. */
export function dayRange(from: string, to: string): { from: string; to: string } {
  const start = (day: string, add: number) => {
    const d = new Date(`${day}T00:00:00`);
    if (Number.isNaN(d.getTime())) return "";
    d.setDate(d.getDate() + add);
    return d.toISOString();
  };
  return { from: from ? start(from, 0) : "", to: to ? start(to, 1) : "" };
}

export function useAuditFilter() {
  const [actor, setActor] = useState("");
  const [action, setAction] = useState("");
  const [fromDay, setFrom] = useState("");
  const [toDay, setTo] = useState("");
  const range = dayRange(fromDay, toDay);
  // the log is fetched when typing pauses, not at each keystroke
  const query: AuditFilter = { actor: useDebounced(actor), action: useDebounced(action), ...range };
  return { actor, setActor, action, setAction, fromDay, setFrom, toDay, setTo, range, query };
}

/** The toast after checking a chain's hashes. */
export function useVerify(verify: () => Promise<AuditVerification>) {
  const toast = useToast();
  return useMutation({
    mutationFn: verify,
    onSuccess: (v) => {
      if (v.first_break) toast.error("Audit chain is broken", `First break at event ${v.first_break.seq}: ${v.first_break.reason}`);
      else if (v.complete === false) toast.error("The check did not finish", "This log is too long to check at once. The background check will finish it; try again later.");
      else if (v.ok) toast.success("Audit chain verified", `${v.events} events checked, no tampering found.`);
      else toast.error("Audit chain is broken", "The check failed.");
    },
    onError: (e) => toast.error("Couldn't verify", errorText(e)),
  });
}

function actorLabel(e: AuditEvent): string {
  const a = e.actor;
  return a.email || a.id?.slice(0, 8) || a.kind;
}

export function AuditLog({ filter, queryKey, load }: { filter: ReturnType<typeof useAuditFilter>; queryKey: QueryKey; load: (q: AuditFilter & { cursor: string }) => Promise<AuditPage> }) {
  const [open, setOpen] = useState<number | null>(null);
  const log = useInfiniteQuery({
    queryKey: [...queryKey, filter.query.actor, filter.query.action, filter.query.from, filter.query.to],
    initialPageParam: "",
    queryFn: ({ pageParam }) => load({ ...filter.query, cursor: pageParam }),
    getNextPageParam: (p) => p.next_cursor ?? undefined,
  });
  const events = log.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <>
      <div className="mb-3 flex flex-wrap gap-2">
        <div className="relative max-w-xs">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-fg-subtle" aria-hidden />
          <Input aria-label="Filter by action" placeholder="Action prefix, e.g. membership." value={filter.action} onChange={(e) => filter.setAction(e.target.value)} className="pl-8" />
        </div>
        <Input aria-label="Filter by actor" placeholder="Actor email" value={filter.actor} onChange={(e) => filter.setActor(e.target.value)} className="max-w-xs" />
        <label className="flex items-center gap-1.5 text-xs text-fg-muted">
          From
          <Input type="date" value={filter.fromDay} max={filter.toDay || undefined} onChange={(e) => filter.setFrom(e.target.value)} className="w-36" />
        </label>
        <label className="flex items-center gap-1.5 text-xs text-fg-muted">
          To
          <Input type="date" value={filter.toDay} min={filter.fromDay || undefined} onChange={(e) => filter.setTo(e.target.value)} className="w-36" />
        </label>
      </div>
      {log.isPending ? (
        <LoadingRows />
      ) : log.isError ? (
        log.error instanceof ApiError && log.error.forbidden ? <Forbidden error={log.error} what="read the audit log" /> : <ErrorState error={log.error} onRetry={() => void log.refetch()} />
      ) : events.length === 0 ? (
        <EmptyState icon={<ScrollText />} title="No events match" />
      ) : (
        <>
          <Table>
            <THead>
              <tr>
                <Th>When</Th>
                <Th>Actor</Th>
                <Th>Action</Th>
                <Th className="hidden md:table-cell">Target</Th>
              </tr>
            </THead>
            <tbody>
              {events.map((e) => (
                <Tr key={e.id} onClick={() => setOpen(open === e.id ? null : e.id)} className="cursor-pointer">
                  <Td className="whitespace-nowrap text-fg-muted">{new Date(e.time).toLocaleString()}</Td>
                  <Td>
                    <div className="flex items-center gap-1.5">
                      {actorLabel(e)}
                      {e.actor.kind !== "user" ? <Badge>{e.actor.kind}</Badge> : null}
                    </div>
                  </Td>
                  <Td>
                    <button
                      type="button"
                      aria-expanded={open === e.id}
                      aria-controls={open === e.id ? `audit-event-${e.id}` : undefined}
                      title="Show or hide the event's details"
                      onClick={(ev) => {
                        ev.stopPropagation(); // the row toggles too
                        setOpen(open === e.id ? null : e.id);
                      }}
                      className="flex items-center gap-1 rounded text-left"
                    >
                      <ChevronRight aria-hidden className={cx("size-3.5 shrink-0 text-fg-subtle", open === e.id && "rotate-90")} />
                      <code className="text-xs">{e.action}</code>
                    </button>
                    {open === e.id ? (
                      <pre id={`audit-event-${e.id}`} className="mt-2 max-w-xl overflow-x-auto rounded-md bg-bg-muted p-2 text-[11px] whitespace-pre-wrap">
                        {JSON.stringify({ target: e.target, ip: e.ip, request_id: e.request_id, seq: e.seq, hash: e.hash, data: e.data }, null, 2)}
                      </pre>
                    ) : null}
                  </Td>
                  <Td className="hidden max-w-[16rem] truncate text-fg-muted md:table-cell">{e.target}</Td>
                </Tr>
              ))}
            </tbody>
          </Table>
          {log.hasNextPage ? (
            <div className="mt-3 flex justify-center">
              <Button loading={log.isFetchingNextPage} onClick={() => void log.fetchNextPage()}>
                Load older events
              </Button>
            </div>
          ) : null}
        </>
      )}
    </>
  );
}
