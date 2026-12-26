// SPDX-License-Identifier: Apache-2.0
// What an agent did, for whom, and what was refused (?agent=<id> on the Agents page). Loaded when asked for.
import { useMemo, useState, type ReactNode } from "react";
import { keepPreviousData, useInfiniteQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Download } from "lucide-react";
import { useAppName } from "../../app/appName";
import { mergeNames, sentence } from "../../app/auditSentences";
import { useApp } from "../../app/context";
import { idGroups, memberName, useMembersById } from "../../app/people";
import { paged } from "../../app/queries";
import { save } from "../../app/save";
import { ErrorState, errorText, formatDate, formatDateTime, LoadingRows, relative } from "../../app/states";
import { ApiError } from "../../lib/api";
import type { Agent, AuditFilter, AuditNames } from "../../lib/types";
import { Button, ConfirmDialog, Dialog, InfiniteList, Select, StatusBadge, Tabs } from "../../ui";
import { activityCsv, CSV_ROWS, inApp } from "./activityCsv";

interface Consent {
  id: string;
  user_id: string;
  permissions: string[] | null;
  apps?: { app: string; permissions: string[] }[];
  granted_at: string;
  expires_at: string | null;
}

interface Decision {
  id: string;
  kind: string;
  person_id: string;
  app: string;
  action: string;
  answered_in_matura: boolean;
  occurred_at: string;
}

interface Page<T> {
  items: T[];
  names?: AuditNames;
  next_cursor?: string | null;
}

const SHOWS: Record<string, { label: string; ask?: Partial<AuditFilter> }> = {
  all: { label: "Everything" },
  apps: { label: "In apps", ask: { action: "app.event." } },
  matura: { label: "At Matura" }, // chosen here from what is loaded: the server is asked for starts of actions
  refused: { label: "Refused", ask: { outcome: "refused" } },
};

const DECIDED: Record<string, string> = { approval: "approved", rejection: "rejected", override: "overrode", intervention: "stepped in on", stop: "stopped" };

const root = (tid: string, id: string) => ["tenant", tid, "agent", id] as const;
const path = (tid: string, id: string) => `/v1/tenants/${encodeURIComponent(tid)}/agents/${encodeURIComponent(id)}`;

const Part = ({ children }: { children: ReactNode }) => <div className="flex flex-col gap-3">{children}</div>;
const Quiet = ({ children }: { children: ReactNode }) => <p className="text-small text-fg-muted">{children}</p>;
const LIST = "divide-y divide-border rounded-md border border-border";

function Did({ tid, id }: { tid: string; id: string }) {
  const { ep } = useApp();
  const [shows, setShows] = useState("all");
  const ask = SHOWS[shows]!.ask;
  const log = useInfiniteQuery({
    ...paged([...root(tid, id), "log", ask ?? {}], (cursor) => ep.audit(tid, { actor: id, limit: "25", ...ask, cursor })),
    placeholderData: keepPreviousData,
  });
  const names = useMemo(() => mergeNames(log.data?.pages ?? []), [log.data]);
  const loaded = log.data?.pages.flatMap((p) => p.items) ?? [];
  const shown = shows === "matura" ? loaded.filter((e) => !inApp(e)) : loaded;
  return (
    <Part>
      <Select aria-label="Show" value={shows} onChange={(e) => setShows(e.target.value)} className="w-auto self-start">
        {Object.entries(SHOWS).map(([value, { label }]) => (
          <option key={value} value={value}>
            {label}
          </option>
        ))}
      </Select>
      <InfiniteList
        query={log}
        items={() => shown}
        skeleton={<LoadingRows rows={3} />}
        renderError={(error, retry) => <ErrorState error={error} onRetry={retry} />}
        empty={
          <Quiet>
            {log.hasNextPage
              ? "None among the events loaded so far."
              : shows === "refused"
                ? "Nothing was refused."
                : "Nothing yet. What this agent does at Matura is recorded here; what it does inside an app appears when the app reports it."}
          </Quiet>
        }
      >
        {(events) => (
          <ol className={LIST}>
            {events.map((e) => (
              <li key={e.id} className="flex flex-col gap-0.5 px-3 py-2">
                <span className="text-small wrap-anywhere text-fg">{sentence(e, names)}</span>
                <time dateTime={e.time} className="text-caption font-normal text-fg-muted">
                  {formatDateTime(e.time)}
                </time>
              </li>
            ))}
          </ol>
        )}
      </InfiniteList>
      {shown.length ? (
        <div className="flex flex-col items-start gap-1">
          <Button size="sm" icon={<Download aria-hidden className="size-3.5" />} disabled={log.isPlaceholderData} onClick={() => save(new Blob([activityCsv(shown, names)], { type: "text/csv;charset=utf-8" }), `agent-activity-${id}.csv`)}>
            Download what is shown (CSV)
          </Button>
          <Quiet>
            {shown.length > CSV_ROWS ? `The file holds the newest ${CSV_ROWS.toLocaleString()}. ` : ""}
            The whole log, with its proof, is under{" "}
            <Link to="/t/$tid/audit" params={{ tid }} search={{ actor: id } as never} className="text-accent-text underline">
              Audit log
            </Link>{" "}
            › Export.
          </Quiet>
        </div>
      ) : null}
    </Part>
  );
}

const allowed = (c: Consent) =>
  c.apps ? c.apps.map((a) => `${a.app}: ${a.permissions.join(", ") || "nothing"}`).join(" · ") || "nothing" : c.permissions ? c.permissions.join(", ") || "nothing" : "everything both may do";

function ActsFor({ tid, id, agent, canManage }: { tid: string; id: string; agent: Agent; canManage: boolean }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const [ending, setEnding] = useState<Consent | null>(null);
  const consents = useInfiniteQuery(paged([...root(tid, id), "consents"], (cursor) => ep.client.get<Page<Consent>>(`${path(tid, id)}/consents?limit=50${cursor && `&cursor=${encodeURIComponent(cursor)}`}`)));
  const people = useMembersById(tid, idGroups(consents.data?.pages.flatMap((p) => p.items.map((c) => c.user_id)) ?? []));
  const name = (c: Consent) => memberName(people.byId.get(c.user_id) ?? { user_id: c.user_id, display_name: null, email: null });
  const withdraw = useMutation({
    mutationFn: (c: Consent) => ep.client.del(`${path(tid, id)}/consents/${encodeURIComponent(c.id)}`),
    onSuccess: () => setEnding(null),
    onSettled: () => void qc.invalidateQueries({ queryKey: [...root(tid, id), "consents"] }),
  });
  return (
    <Part>
      {agent.consent === "required" ? null : <Quiet>People are not asked first: it may act for any member here, and do only what both of them may.</Quiet>}
      <InfiniteList
        query={consents}
        items={(d) => d.pages.flatMap((p) => p.items)}
        skeleton={<LoadingRows rows={1} />}
        renderError={(error, retry) => <ErrorState error={error} onRetry={retry} />}
        empty={agent.consent === "required" ? <Quiet>Nobody has allowed it to act for them.</Quiet> : null}
      >
        {(list) => (
          <ul className={LIST}>
            {list.map((c) => (
              <li key={c.id} className="flex items-center justify-between gap-3 px-3 py-2">
                <div className="min-w-0 text-small">
                  <div className="font-medium wrap-anywhere text-fg">{name(c)}</div>
                  <div className="wrap-anywhere text-fg-muted">
                    {allowed(c)}, {c.expires_at ? `until ${formatDate(c.expires_at)}` : "with no end"}
                  </div>
                </div>
                {canManage ? (
                  <Button
                    size="sm"
                    variant="danger-ghost"
                    aria-label={`Withdraw what ${name(c)} allowed`}
                    onClick={() => {
                      withdraw.reset();
                      setEnding(c);
                    }}
                  >
                    Withdraw
                  </Button>
                ) : null}
              </li>
            ))}
          </ul>
        )}
      </InfiniteList>
      <ConfirmDialog
        open={ending !== null}
        onClose={() => setEnding(null)}
        onConfirm={() => ending && withdraw.mutate(ending)}
        loading={withdraw.isPending}
        danger
        title={`Stop ${agent.name} acting for ${ending ? name(ending) : ""}?`}
        description={agent.consent === "required" ? "Its tokens for this person stop at once. They can allow it again." : "Its tokens for this person stop at once. This agent does not ask people first, so it can get new ones."}
        confirmLabel="Withdraw"
        error={withdraw.error && errorText(withdraw.error)}
      />
    </Part>
  );
}

function Decisions({ tid, id }: { tid: string; id: string }) {
  const { ep } = useApp();
  const list = useInfiniteQuery(paged([...root(tid, id), "oversight"], (cursor) => ep.client.get<Page<Decision>>(`${path(tid, id)}/oversight?include=names&limit=25${cursor && `&cursor=${encodeURIComponent(cursor)}`}`)));
  const names = mergeNames(list.data?.pages ?? []);
  return (
    <Part>
      <InfiniteList
        query={list}
        items={(d) => d.pages.flatMap((p) => p.items)}
        skeleton={<LoadingRows rows={1} />}
        renderError={(error, retry) => (error instanceof ApiError && error.notFound ? <Quiet>None: no agent here had this id.</Quiet> : <ErrorState error={error} onRetry={retry} />)}
        empty={<Quiet>No app has asked or reported what a person decided about it.</Quiet>}
      >
        {(all) => (
          <ol className={LIST}>
            {all.map((d) => (
              <li key={`${d.app}/${d.id}`} className="flex flex-col gap-0.5 px-3 py-2">
                <span className="text-small wrap-anywhere text-fg">
                  <bdi>{names.users?.[d.person_id] ?? d.person_id.slice(0, 8)}</bdi> <strong className="font-medium">{DECIDED[d.kind] ?? d.kind}</strong>: <bdi>{d.action}</bdi>
                </span>
                <span className="text-caption font-normal text-fg-muted">
                  <bdi>{names.apps?.[d.app] ?? d.app}</bdi>, <time dateTime={d.occurred_at}>{formatDateTime(d.occurred_at)}</time>, {d.answered_in_matura ? "answered at Matura" : "reported by the app"}
                </span>
              </li>
            ))}
          </ol>
        )}
      </InfiniteList>
    </Part>
  );
}

function Head({ tid, agent }: { tid: string; agent: Agent }) {
  const people = useMembersById(tid, idGroups([agent.owner_id]));
  const owner = agent.owner_id ? people.byId.get(agent.owner_id) : undefined;
  const appName = useAppName();
  const roles = (agent.grants ?? []).filter((g) => g.status === "active").map((g) => `${appName(g.app)}: ${g.role}`);
  const facts: [string, ReactNode][] = [
    ["Owner", owner ? memberName(owner) : agent.owner_id ? agent.owner_id.slice(0, 8) : "Nobody"],
    ["Last token", agent.last_token_at ? <time dateTime={agent.last_token_at}>{relative(agent.last_token_at)}</time> : "None recorded yet"],
    ["Roles", roles.join(" · ") || "None"],
  ];
  return (
    <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-small">
      {facts.map(([label, value]) => (
        <div key={label} className="contents">
          <dt className="text-fg-muted">{label}</dt>
          <dd className="min-w-0 wrap-anywhere text-fg">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

/** agent is missing for an id that is not in the list, as of an agent that was deleted: its records are still there. */
export function Activity({ tid, id, agent, canManage, onClose }: { tid: string; id: string; agent?: Agent; canManage: boolean; onClose: () => void }) {
  const [tab, setTab] = useState<"did" | "for" | "decisions">("did");
  return (
    <Dialog
      variant="sheet"
      open
      onClose={onClose}
      title={agent ? `Activity of ${agent.name}` : "Activity of an agent that is not here"}
      description={
        agent ? (
          <span className="flex items-center gap-1.5">
            {agent.kind === "agent" ? "AI agent" : "Service account"} <StatusBadge kind="user" status={agent.status} />
          </span>
        ) : (
          "It may have been deleted. What was recorded of it stays."
        )
      }
      footer={<Button onClick={onClose}>Done</Button>}
    >
      {agent ? <Head tid={tid} agent={agent} /> : null}
      <Tabs
        label="Activity"
        tabs={[{ id: "did", label: "What it did" }, ...(agent ? [{ id: "for" as const, label: "Acts for" }] : []), { id: "decisions", label: "People's decisions" }]}
        value={tab}
        onChange={setTab}
      >
        {tab === "did" ? <Did tid={tid} id={id} /> : tab === "decisions" ? <Decisions tid={tid} id={id} /> : agent ? <ActsFor tid={tid} id={id} agent={agent} canManage={canManage} /> : null}
      </Tabs>
    </Dialog>
  );
}
