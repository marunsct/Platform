// SPDX-License-Identifier: Apache-2.0
// What apps ask the person to approve for an agent (technical specification §20.6). Loaded with ?approval=.
// The first line of a request is Matura's. The app's own words come after "<App> says:", as characters and never as a
// link: an app can write anything there.
import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useApp } from "../../app/context";
import { errorText, formatDateTime, QueryView } from "../../app/states";
import type { Approval } from "../../lib/types";
import { Button, Card, InlineAlert, Section } from "../../ui";

const KEY = ["me", "approvals"];

/** The time, looked at again every few seconds, so that a request runs out in front of the person. */
function useNow(): number {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 5_000);
    return () => clearInterval(timer);
  }, []);
  return now;
}

/** "2 minutes": whole minutes, and hours from two on. */
function span(ms: number): string {
  const minutes = Math.floor(ms / 60_000);
  if (minutes < 1) return "less than a minute";
  const [n, unit] = minutes < 120 ? [minutes, "minute"] : [Math.floor(minutes / 60), "hour"];
  return `${n} ${unit}${n === 1 ? "" : "s"}`;
}

const agentOf = (a: Approval) => `${a.agent_name || "An agent that was deleted"} (${a.agent_kind === "service" ? "service account" : "agent"})`;

/** How a request ended, in a sentence. */
function outcome(a: Approval): string {
  if (a.state === "approved") return `Approved. ${a.app_name} can go on once.`;
  if (a.state === "used") return `Approved, and ${a.app_name} went on.`;
  if (a.state === "refused") return "Refused.";
  return a.decided_at ? `Approved, but ${a.app_name} did not go on in time.` : "This request ran out.";
}

function Request({ a, now, focus }: { a: Approval; now: number; focus: boolean }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (focus) ref.current?.focus();
  }, [focus]);
  const answer = useMutation({
    mutationFn: (what: "approve" | "refuse") => ep.client.post<Approval>(`/v1/me/approvals/${encodeURIComponent(a.id)}:${what}`),
    onSuccess: (done) => qc.setQueryData<Approval[]>(KEY, (all) => all?.map((x) => (x.id === done.id ? done : x))),
    // it may have run out or been answered elsewhere; the error stays beside it
    onSettled: () => qc.invalidateQueries({ queryKey: KEY }),
  });
  const left = Date.parse(a.expires_at) - now;
  const open = a.state === "pending" && left > 0;
  const shown = answer.data && a.state === "pending" ? answer.data : a;
  return (
    <Card className="p-4 text-body" role="group" aria-label={`Request of ${a.app_name}`} tabIndex={-1} ref={ref}>
      <p className="break-words text-fg">
        <bdi>{agentOf(a)}</bdi> wants to use <strong className="font-semibold">{a.permission}</strong> in <bdi>{a.app_name}</bdi>, in <bdi>{a.tenant_name}</bdi>.
      </p>
      <p className="mt-2 break-words text-fg-muted">
        <bdi>{a.app_name}</bdi> says: <bdi className="text-fg">{a.summary}</bdi>
      </p>
      <p className="mt-2 text-small text-fg-muted">
        Asked {span(Math.max(now - Date.parse(a.created_at), 0))} ago.{open ? ` Expires in ${span(left)}.` : ""}
      </p>
      <p role="status" className={open && !answer.data ? "sr-only" : "mt-3 font-medium text-fg"}>
        {open && !answer.data ? "" : shown.state === "pending" ? "This request ran out." : outcome(shown)}
      </p>
      {answer.error ? (
        <InlineAlert tone="danger" className="mt-3">
          {errorText(answer.error)}
        </InlineAlert>
      ) : null}
      {open && !answer.data ? (
        <div className="mt-3 flex flex-wrap gap-2">
          <Button variant="primary" disabled={answer.isPending} loading={answer.isPending && answer.variables === "approve"} onClick={() => answer.mutate("approve")}>
            Approve
          </Button>
          <Button disabled={answer.isPending} loading={answer.isPending && answer.variables === "refuse"} onClick={() => answer.mutate("refuse")}>
            Refuse
          </Button>
        </div>
      ) : null}
    </Card>
  );
}

/** asked is the request the person came for: it is shown in full whatever became of it. */
export function Approvals({ asked }: { asked: string }) {
  const { ep } = useApp();
  const now = useNow();
  const list = useQuery({
    queryKey: KEY,
    queryFn: async () => (await ep.client.get<{ items: Approval[] }>("/v1/me/approvals")).items,
    refetchInterval: 15_000,
  });
  // those shown in full, in the order they came: one that is answered stays where it was
  const shown = useRef(new Set([asked]));
  return (
    <Section title="Requests waiting for you" description="An app asks before an agent does something. Approve only what you expected.">
      <QueryView query={list} rows={2}>
        {(all) => {
          for (const a of all) if (a.state === "pending") shown.current.add(a.id);
          const cards = [...shown.current].flatMap((id) => all.find((a) => a.id === id) ?? []);
          const rest = all.filter((a) => !cards.includes(a));
          return (
            <div className="flex flex-col gap-4">
              {all.some((a) => a.id === asked) ? null : (
                <p className="text-body text-fg-muted">The request you opened is not among yours. It may have been for someone else, or it is no longer kept.</p>
              )}
              {cards.map((a) => (
                <Request key={a.id} a={a} now={now} focus={a.id === asked} />
              ))}
              {rest.length ? (
                <div>
                  <h3 className="text-body font-medium text-fg">Answered in the last 7 days</h3>
                  <ul className="mt-2 divide-y divide-border rounded-md border border-border bg-bg-elevated">
                    {rest.map((a) => (
                      <li key={a.id} className="px-4 py-3 text-small break-words text-fg-muted">
                        <p className="text-fg">
                          <bdi>{agentOf(a)}</bdi>: {a.permission} in <bdi>{a.app_name}</bdi>, in <bdi>{a.tenant_name}</bdi>
                        </p>
                        <p>
                          <bdi>{a.app_name}</bdi> says: <bdi>{a.summary}</bdi>
                        </p>
                        <p>
                          {outcome(a)} {formatDateTime(a.decided_at ?? a.expires_at)}
                        </p>
                      </li>
                    ))}
                  </ul>
                </div>
              ) : null}
            </div>
          );
        }}
      </QueryView>
    </Section>
  );
}
