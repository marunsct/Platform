// SPDX-License-Identifier: Apache-2.0
// What an app holds of an organisation's data and who deletes it (ADR 0012 §9): the lines an organisation's admins read
// before they delete the organisation, built from the app's declared data map and Matura's own counts. Nothing here
// names a server.
import { useQuery } from "@tanstack/react-query";
import { useApp } from "../app/context";
import { IntegrationPanel, IsolationPanel } from "../app/Isolation";
import { formatDateTime } from "../app/states";
import { checkSentence, type DataCheck } from "../lib/bindings";
import type { App, IntegrationInfo, IsolationPublic } from "../lib/types";

interface Service {
  service: string;
  delete_by: "app" | "matura" | "agent";
  tables: number;
  checked: boolean;
  files?: string[];
  objects?: string[];
  keys?: string[];
  kept?: { table: string; reason: string }[];
  last_check: DataCheck | null;
}

interface OrgData {
  app: string;
  declared: boolean;
  services: Service[];
  outside: { what: string; who: "app" | "customer" | "operator" }[];
  isolation?: IsolationPublic;
  integration?: IntegrationInfo;
}

const who: Record<OrgData["outside"][number]["who"], string> = {
  app: "the app deletes it",
  customer: "yours to delete in your own tools",
  operator: "the operator's backups, which expire",
};

const list = (names: string[]) => names.join(", ");

function deletes(by: Service["delete_by"]): string {
  if (by === "matura") return "Matura deletes them";
  if (by === "agent") return "Matura's agent beside the app deletes them";
  return "It deletes them itself";
}

function ServiceLines({ app, s, several }: { app: App; s: Service; several: boolean }) {
  const c = s.last_check;
  return (
    <li className="flex flex-col gap-1">
      {several ? <span className="font-medium text-fg">{s.service}</span> : null}
      <p>
        {app.name} keeps this organisation's records in {s.tables} table{s.tables === 1 ? "" : "s"} of its own database. {deletes(s.delete_by)} when the organisation is deleted, after the grace period.
      </p>
      {s.checked ? (
        <p>
          Matura counts the rows afterwards and keeps a report.
          {c ? ` Last counted: ${checkSentence(c)}${c.finished_at ? ` (${formatDateTime(c.finished_at)})` : ""}` : ""}
        </p>
      ) : (
        <p>Matura cannot check this app's database: the deletion is the app maker's statement.</p>
      )}
      {s.files?.length || s.objects?.length || s.keys?.length ? (
        <p>
          {s.delete_by === "agent" && s.files?.length ? `Deleted by Matura's agent: ${list(s.files)}. ` : s.files?.length ? `Also deleted by the app: files (${list(s.files)}). ` : ""}
          {s.objects?.length ? `Also deleted by the app: stored objects (${list(s.objects)}). ` : ""}
          {s.keys?.length ? `Also deleted by the app: cache keys (${list(s.keys)}).` : ""}
        </p>
      ) : null}
      {s.kept?.map((k) => (
        <p key={k.table}>
          Kept: {k.table.replace(/^public\./, "")}: {k.reason}.
        </p>
      ))}
    </li>
  );
}

export function AppData({ app, tid }: { app: App; tid: string }) {
  const { ep } = useApp();
  const data = useQuery({
    queryKey: ["tenant", tid, "apps", app.slug, "data"],
    queryFn: () => ep.client.get<OrgData>(`/v1/tenants/${encodeURIComponent(tid)}/apps/${encodeURIComponent(app.slug)}/data`),
    retry: false,
  });
  if (!data.data) return null; // a refusal or a failure: this is information, not something to act on
  const d = data.data;
  return (
    <section aria-label={`What ${app.name} holds`} className="flex flex-col gap-2 border-t border-border px-4 py-3 text-body text-fg-muted">
      {d.isolation ? <IsolationPanel appName={app.name} iso={d.isolation} /> : null}
      {d.integration ? <IntegrationPanel appName={app.name} info={d.integration} /> : null}
      <h3 className="text-small font-medium text-fg">What {app.name} holds and who deletes it</h3>
      {d.declared ? (
        <ul className="flex flex-col gap-3">
          {d.services.map((s) => (
            <ServiceLines key={s.service} app={app} s={s} several={d.services.length > 1} />
          ))}
        </ul>
      ) : (
        <p>This app has not declared what it holds. Matura cannot delete or check its data.</p>
      )}
      {d.outside.length ? (
        <ul aria-label="Not deleted by us" className="flex list-disc flex-col gap-0.5 pl-5">
          {d.outside.map((o) => (
            <li key={o.what}>
              Not deleted by us: {o.what} ({who[o.who]}).
            </li>
          ))}
        </ul>
      ) : null}
    </section>
  );
}
