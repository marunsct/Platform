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
import { space, t } from "../../i18n";
import { parts } from "../../i18nParts";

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
  if (minutes < 1) return t("less than a minute");
  if (minutes < 120) return minutes === 1 ? t("1 minute") : t("{n} minutes", { n: minutes });
  return t("{n} hours", { n: Math.floor(minutes / 60) });
}

const agentOf = (a: Approval) => {
  const name = a.agent_name || t("An agent that was deleted");
  return a.agent_kind === "service" ? t("{name} (service account)", { name }) : t("{name} (agent)", { name });
};

/** How a request ended, in a sentence. */
function outcome(a: Approval): string {
  if (a.state === "approved") return t("Approved. {app} can go on once.", { app: a.app_name });
  if (a.state === "used") return t("Approved, and {app} went on.", { app: a.app_name });
  if (a.state === "refused") return t("Refused.");
  return a.decided_at ? t("Approved, but {app} did not go on in time.", { app: a.app_name }) : t("This request ran out.");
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
  const asked = now - Date.parse(a.created_at);
  const open = a.state === "pending" && left > 0;
  const shown = answer.data && a.state === "pending" ? answer.data : a;
  return (
    <Card className="p-4 text-body" role="group" aria-label={t("Request of {app}", { app: a.app_name })} tabIndex={-1} ref={ref}>
      <p className="break-words text-fg">
        {parts(t("{agent} wants to use {permission} in {app}, in {organisation}."), {
          agent: <bdi>{agentOf(a)}</bdi>,
          permission: <strong className="font-semibold">{a.permission}</strong>,
          app: <bdi>{a.app_name}</bdi>,
          organisation: <bdi>{a.tenant_name}</bdi>,
        })}
      </p>
      <p className="mt-2 break-words text-fg-muted">
        {parts(t("{app} says: {words}"), { app: <bdi>{a.app_name}</bdi>, words: <bdi className="text-fg">{a.summary}</bdi> })}
      </p>
      <p className="mt-2 text-small text-fg-muted">
        {asked < 60_000 ? t("Asked less than a minute ago.") : t("Asked {time} ago.", { time: span(asked) })}
        {open ? space + t("Expires in {time}.", { time: span(left) }) : ""}
      </p>
      <p role="status" className={open && !answer.data ? "sr-only" : "mt-3 font-medium text-fg"}>
        {open && !answer.data ? "" : shown.state === "pending" ? t("This request ran out.") : outcome(shown)}
      </p>
      {answer.error ? (
        <InlineAlert tone="danger" className="mt-3">
          {errorText(answer.error)}
        </InlineAlert>
      ) : null}
      {open && !answer.data ? (
        <div className="mt-3 flex flex-wrap gap-2">
          <Button variant="primary" disabled={answer.isPending} loading={answer.isPending && answer.variables === "approve"} onClick={() => answer.mutate("approve")}>
            {t("Approve")}
          </Button>
          <Button disabled={answer.isPending} loading={answer.isPending && answer.variables === "refuse"} onClick={() => answer.mutate("refuse")}>
            {t("Refuse")}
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
    <Section title={t("Requests waiting for you")} description={t("An app asks before an agent does something. Approve only what you expected.")}>
      <QueryView query={list} rows={2}>
        {(all) => {
          for (const a of all) if (a.state === "pending") shown.current.add(a.id);
          const cards = [...shown.current].flatMap((id) => all.find((a) => a.id === id) ?? []);
          const rest = all.filter((a) => !cards.includes(a));
          return (
            <div className="flex flex-col gap-4">
              {all.some((a) => a.id === asked) ? null : (
                <p className="text-body text-fg-muted">{t("The request you opened is not among yours. It may have been for someone else, or it is no longer kept.")}</p>
              )}
              {cards.map((a) => (
                <Request key={a.id} a={a} now={now} focus={a.id === asked} />
              ))}
              {rest.length ? (
                <div>
                  <h3 className="text-body font-medium text-fg">{t("Answered in the last 7 days")}</h3>
                  <ul className="mt-2 divide-y divide-border rounded-md border border-border bg-bg-elevated">
                    {rest.map((a) => (
                      <li key={a.id} className="px-4 py-3 text-small break-words text-fg-muted">
                        <p className="text-fg">
                          {parts(t("{agent}: {permission} in {app}, in {organisation}"), {
                            agent: <bdi>{agentOf(a)}</bdi>,
                            permission: a.permission,
                            app: <bdi>{a.app_name}</bdi>,
                            organisation: <bdi>{a.tenant_name}</bdi>,
                          })}
                        </p>
                        <p>
                          {parts(t("{app} says: {words}"), { app: <bdi>{a.app_name}</bdi>, words: <bdi>{a.summary}</bdi> })}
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
