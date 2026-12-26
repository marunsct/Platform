// SPDX-License-Identifier: Apache-2.0
// A chain of the audit log as a filtered list: an organisation's own (pages/Audit.tsx) and the installation's
// (operator/Audit.tsx).
import { useLayoutEffect, useMemo, useRef, useState, type Ref } from "react";
import { useInfiniteQuery, useMutation, type QueryKey } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import { useWindowVirtualizer } from "@tanstack/react-virtual";
import { ChevronRight, ScrollText } from "lucide-react";
import { ApiError } from "../lib/api";
import type { AuditEvent, AuditFilter, AuditNames, AuditPage, AuditVerification } from "../lib/types";
import { Badge, Button, cx, Details, EmptyState, FilterBar, InfiniteList, Table, Td, Th, THead, useToast, type FilterField } from "../ui";
import { INSTALLATION_GROUPS, mergeNames, reported, sentence, TENANT_GROUPS, type ActionGroup } from "./auditSentences";
import { auditQuery } from "./queries";
import { ErrorState, Forbidden, LoadingRows, errorText } from "./states";
import { locale } from "../i18n";

const FILTERS = ["actor", "action", "from", "to", "via"] as const;
type FilterName = (typeof FILTERS)[number];
type Chosen = Partial<Record<FilterName, string>>;

/** The log's filters, kept in the address, so that reloading keeps them and they can be linked to. */
export function useAuditFilter() {
  const search = useSearch({ strict: false }) as Chosen;
  const navigate = useNavigate();
  const inAddress: Chosen = Object.fromEntries(FILTERS.flatMap((n) => (search[n] ? [[n, search[n]]] : [])));
  const address = JSON.stringify(inAddress);
  // held here too: a second change made before the address has followed the first must not lose it
  const [held, setHeld] = useState({ address, values: inAddress });
  if (held.address !== address) setHeld({ address, values: inAddress });
  const values = held.values;
  const set = (next: Chosen) => {
    setHeld({ address, values: next });
    const change = (now: Record<string, unknown>) => ({ ...now, ...Object.fromEntries(FILTERS.map((n) => [n, next[n] || undefined])) });
    void navigate({ search: change, replace: true, resetScroll: false } as never);
  };
  const fromDay = values.from ?? "";
  const toDay = values.to ?? "";
  const query = auditQuery(values);
  return { values, set, fromDay, toDay, range: { from: query.from, to: query.to }, query };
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

/** The filters. An action that the address holds and no choice covers (an older link) is a choice of its own. */
const fields = (groups: ActionGroup[], action = ""): FilterField[] => [
  {
    type: "select",
    name: "action",
    label: "What",
    options: [
      { value: "", label: "Everything" },
      ...groups,
      ...(action && !groups.some((g) => g.value === action) ? [{ value: action, label: `Actions starting ${action}` }] : []),
    ],
  },
  { type: "search", name: "actor", label: "Filter by actor", placeholder: "Actor email" },
  { type: "date", name: "from", label: "From" },
  { type: "date", name: "to", label: "To" },
  {
    type: "select",
    name: "via",
    label: "Made through",
    options: [
      { value: "", label: "All changes" },
      { value: "assistant", label: "Via the assistant" },
    ],
  },
];

/** Beyond this many loaded events only the rows near the window are in the document. */
export const VIRTUAL_ABOVE = 200;

interface RowProps {
  event: AuditEvent;
  names: AuditNames;
  open: boolean;
  toggle: () => void;
  measure?: Ref<HTMLTableRowElement>;
  index?: number;
}

function EventRow({ event: e, names, open, toggle, measure, index }: RowProps) {
  const details = `audit-event-${e.id}`;
  const by = reported(e, names);
  return (
    <tr ref={measure} data-index={index} role="row" onClick={toggle} className="cursor-pointer border-b border-border last:border-b-0 hover:bg-bg-subtle">
      <Td role="cell" data-label="When" className="whitespace-nowrap text-fg-muted">
        {new Date(e.time).toLocaleString(locale)}
      </Td>
      <Td role="cell" data-label="Actor">
        <div className="flex min-w-0 flex-wrap items-center gap-1.5 break-all sm:min-w-40">
          {by ? (
            <span className="wrap-anywhere">
              {by.actor}
              {e.actor.kind !== "app" ? <span className="text-fg-muted">, reported by {by.app}</span> : null}
            </span>
          ) : (
            actorLabel(e)
          )}
          {e.actor.kind !== "user" ? <Badge>{e.actor.kind}</Badge> : null}
          {e.actor.via?.kind === "assistant" ? <Badge>via assistant</Badge> : null}
        </div>
      </Td>
      <Td role="cell" data-title="" className={cx(open && "py-2")}>
        <div className="w-full min-w-0">
          <button
            type="button"
            aria-expanded={open}
            aria-controls={open ? details : undefined}
            title="Show or hide the event's details"
            onClick={(ev) => {
              ev.stopPropagation(); // the row toggles too
              toggle();
            }}
            className="flex min-h-(--control-h-sm) items-start gap-1 rounded-sm py-1 text-left"
          >
            <ChevronRight aria-hidden className={cx("mt-0.5 size-3.5 shrink-0 text-fg-subtle transition-transform", open && "rotate-90")} />
            <span className="min-w-0 wrap-anywhere">{sentence(e, names)}</span>
          </button>
          {open ? (
            // reading or opening the JSON does not close the event
            <div onClick={(ev) => ev.stopPropagation()} className="mt-2 max-w-xl cursor-auto">
              <Details
                id={details}
                facts={[
                  { label: "Action", value: e.action, mono: true },
                  { label: "Target", value: e.target || "—", mono: true },
                  { label: "IP address", value: e.ip || "—", mono: true },
                  { label: "Request", value: e.request_id || "—", mono: true },
                  { label: "Sequence number", value: String(e.seq), mono: true },
                ]}
                json={{ action: e.action, target: e.target, ip: e.ip, request_id: e.request_id, seq: e.seq, hash: e.hash, data: e.data }}
              />
            </div>
          ) : null}
        </div>
      </Td>
    </tr>
  );
}

interface RowsProps {
  events: AuditEvent[];
  names: AuditNames;
  open: number | null;
  setOpen: (id: number | null) => void;
}

const rowOf = ({ names, open, setOpen }: RowsProps, e: AuditEvent) => ({ event: e, names, open: open === e.id, toggle: () => setOpen(open === e.id ? null : e.id) });

/** The height of the rows that are left out above or below those shown. */
function Gap({ height }: { height: number }) {
  return height > 0 ? (
    <tr aria-hidden className="border-0! p-0!">
      <td colSpan={3} className="p-0!" style={{ height }} />
    </tr>
  ) : null;
}

function VirtualRows(props: RowsProps) {
  const { events } = props;
  const body = useRef<HTMLTableSectionElement>(null);
  const [top, setTop] = useState(0);
  // where the rows start on the page, which moves when what is above them changes
  useLayoutEffect(() => {
    if (body.current) setTop(Math.round(body.current.getBoundingClientRect().top + window.scrollY));
  });
  const virtual = useWindowVirtualizer({ count: events.length, estimateSize: () => 48, overscan: 20, scrollMargin: top, getItemKey: (i) => events[i]!.id });
  const shown = virtual.getVirtualItems();
  const first = shown[0];
  const last = shown.at(-1);
  return (
    <tbody ref={body} role="rowgroup">
      <Gap height={first ? first.start - top : 0} />
      {shown.map((v) => (
        <EventRow key={v.key} {...rowOf(props, events[v.index]!)} measure={virtual.measureElement} index={v.index} />
      ))}
      <Gap height={last ? virtual.getTotalSize() - (last.end - top) : 0} />
    </tbody>
  );
}

function EventTable(props: RowsProps) {
  return (
    <Table label="Audit events" stacked>
      <THead>
        <tr role="row">
          <Th role="columnheader">When</Th>
          <Th role="columnheader">Actor</Th>
          <Th role="columnheader">What happened</Th>
        </tr>
      </THead>
      {props.events.length > VIRTUAL_ABOVE ? (
        <VirtualRows {...props} />
      ) : (
        <tbody role="rowgroup">
          {props.events.map((e) => (
            <EventRow key={e.id} {...rowOf(props, e)} />
          ))}
        </tbody>
      )}
    </Table>
  );
}

interface AuditLogProps {
  filter: ReturnType<typeof useAuditFilter>;
  queryKey: QueryKey;
  load: (q: AuditFilter & { cursor: string }) => Promise<AuditPage>;
  /** The installation's log, whose filter offers other choices than an organisation's. */
  installation?: boolean;
}

export function AuditLog({ filter, queryKey, load, installation }: AuditLogProps) {
  const [open, setOpen] = useState<number | null>(null);
  const log = useInfiniteQuery({
    queryKey: [...queryKey, filter.query.actor, filter.query.action, filter.query.from, filter.query.to, filter.query.via ?? ""],
    initialPageParam: "",
    queryFn: ({ pageParam }) => load({ ...filter.query, cursor: pageParam }),
    getNextPageParam: (p) => p.next_cursor ?? undefined,
    // the events shown stay while a filter loads, but never those of another log (another organisation's)
    placeholderData: (previous, from) => (from && JSON.stringify(from.queryKey.slice(0, queryKey.length)) === JSON.stringify(queryKey) ? previous : undefined),
  });
  const names = useMemo(() => mergeNames(log.data?.pages ?? []), [log.data]);
  const refused = (error: unknown) => (error instanceof ApiError && error.forbidden ? <Forbidden error={error} what="read the audit log" /> : null);
  return (
    <>
      <FilterBar fields={fields(installation ? INSTALLATION_GROUPS : TENANT_GROUPS, filter.values.action)} values={filter.values} onChange={filter.set} />
      {/* a refusal takes away what was shown before it */}
      {refused(log.error) ?? (
        <InfiniteList
          // the button for older events keeps its own words, below
          query={{ ...log, hasNextPage: false }}
          items={(data) => data.pages.flatMap((p) => p.items)}
          skeleton={<LoadingRows />}
          renderError={(error, retry) => <ErrorState error={error} onRetry={retry} />}
          empty={<EmptyState icon={<ScrollText />} title="No events match">{filter.fromDay && filter.toDay && filter.fromDay > filter.toDay ? "The day under From is after the day under To." : undefined}</EmptyState>}
        >
          {(events) => (
            <>
              <EventTable events={events} names={names} open={open} setOpen={setOpen} />
              {log.hasNextPage ? (
                <div className="mt-3 flex justify-center">
                  <Button loading={log.isFetchingNextPage} onClick={() => void log.fetchNextPage()}>
                    Load older events
                  </Button>
                </div>
              ) : null}
            </>
          )}
        </InfiniteList>
      )}
    </>
  );
}
