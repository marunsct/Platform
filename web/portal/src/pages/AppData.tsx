// SPDX-License-Identifier: Apache-2.0
// What an app holds of an organisation's data and who deletes it (ADR 0012 §9): the lines an organisation's admins read
// before they delete the organisation, built from the app's declared data map and Matura's own counts. Nothing here
// names a server.
import { useMutation, useQuery } from "@tanstack/react-query";
import { Download } from "lucide-react";
import { useApp } from "../app/context";
import { IntegrationPanel, IsolationPanel } from "../app/Isolation";
import { useCurrentTenant } from "../app/queries";
import { save } from "../app/save";
import { errorText, formatDateTime } from "../app/states";
import { ApiError } from "../lib/api";
import { checkSentence, type DataCheck } from "../lib/bindings";
import type { App, IntegrationInfo, IsolationPublic } from "../lib/types";
import { Button, InlineAlert } from "../ui";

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

function ServiceLines({ app, tid, s, several }: { app: App; tid: string; s: Service; several: boolean }) {
  const { isOwner } = useCurrentTenant();
  const name = `held-${app.slug}-${s.service}`;
  const c = s.last_check;
  return (
    <li className="flex flex-col gap-1">
      {several ? <span className="font-medium text-fg">{s.service}</span> : null}
      <p id={name}>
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
      {isOwner ? <DataDownload app={app} tid={tid} service={s.service} name={name} /> : null}
    </li>
  );
}

/** Why a download was refused and what to do about it, by the problem's code (internal/api/dataexport.go). */
const REFUSED: Record<string, { title: string; text: string }> = {
  "export-unapproved": {
    title: "An operator has to approve this app's data map first",
    text: "The map says which rows are yours. Ask the installation's operator to approve it as it is now, then try again.",
  },
  "export-unavailable": {
    title: "Downloading this app's data is not set up",
    text: "Ask the installation's operator to register and test the login that reads it.",
  },
  "export-unproven": {
    title: "Matura could not prove that it can read your organisation's rows",
    text: "A file could have left some out. Ask the installation's operator to test the login that reads this app's data.",
  },
  "export-too-large": {
    title: "The data is too large for one download",
    text: "Ask the installation's operator to export it with the command line.",
  },
  "export-failed": {
    title: "The app's data could not be read just now",
    text: "Try again in a few minutes. If it goes on, ask the installation's operator.",
  },
  "export-busy": { title: "Other downloads are running", text: "Try again in a minute." },
};

type Outcome = { kind: "saved"; unproven: number } | { kind: "empty"; unproven: number } | { kind: "link"; link: string };

/** An owner's download of the organisation's rows in one service of the app: a zip, or why there is none. */
function DataDownload({ app, tid, service, name }: { app: App; tid: string; service: string; name: string }) {
  const { ep } = useApp();
  const { entry } = useCurrentTenant();
  const download = useMutation({
    mutationFn: async (): Promise<Outcome> => {
      const path = `/v1/tenants/${encodeURIComponent(tid)}/apps/${encodeURIComponent(app.slug)}/data-export`;
      const res = await ep.client.request<Response>("POST", path, { body: { service }, stream: true });
      if (res.headers.get("Content-Type")?.startsWith("application/json")) {
        const r = (await res.json()) as { link?: string; manifest?: { unproven_tables?: string[] | null } };
        return r.link ? { kind: "link", link: r.link } : { kind: "empty", unproven: r.manifest?.unproven_tables?.length ?? 0 };
      }
      const file = await res.blob().catch(() => {
        throw new ApiError(0, "network", "The download was cut off. Try again.");
      });
      save(file, `${[app.slug, entry?.slug ?? tid, ...(service === "main" ? [] : [service]), "data"].join("-")}.zip`);
      return { kind: "saved", unproven: Number(res.headers.get("Matura-Export-Unproven-Tables") ?? 0) };
    },
  });
  const said = download.data;
  const refused = download.error instanceof ApiError ? REFUSED[download.error.code] : undefined;
  return (
    <div className="flex flex-col items-start gap-2">
      <Button size="sm" aria-describedby={name} icon={<Download aria-hidden className="size-3.5" />} loading={download.isPending} onClick={() => download.mutate()}>
        Download this data
      </Button>
      {download.error ? (
        <InlineAlert tone="danger" role="alert" title={refused?.title ?? "Couldn't download the data"}>
          Nothing was downloaded. {refused?.text ?? errorText(download.error)}
        </InlineAlert>
      ) : null}
      {said?.kind === "empty" ? (
        <InlineAlert tone={said.unproven ? "warning" : "info"} role="status" title={said.unproven ? "No rows were found, but that is not certain" : "There is nothing to download"}>
          {said.unproven
            ? `${said.unproven} table${said.unproven === 1 ? "" : "s"} could not be shown to be readable. Ask the installation's operator to test the login that reads this app's data.`
            : `${app.name} holds no rows of your organisation in the tables it exports.`}
        </InlineAlert>
      ) : null}
      {said?.kind === "saved" && said.unproven ? (
        <InlineAlert tone="warning" role="status" title="Downloaded, but it may not be complete">
          {said.unproven} table{said.unproven === 1 ? "" : "s"} could not be shown to be readable: manifest.json in the file names them.
        </InlineAlert>
      ) : null}
      {said?.kind === "link" ? (
        <InlineAlert role="status" title={`${app.name} has an export of its own`}>
          {/^https?:\/\//.test(said.link) ? (
            <a href={said.link} target="_blank" rel="noopener noreferrer" className="text-accent-text underline">
              Open {app.name}'s export
            </a>
          ) : (
            said.link
          )}
        </InlineAlert>
      ) : null}
    </div>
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
            <ServiceLines key={s.service} app={app} tid={tid} s={s} several={d.services.length > 1} />
          ))}
        </ul>
      ) : (
        <p>This app has not told Matura what it stores, so Matura does not count, export or delete its data. The app's maker can say how that is done.</p>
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
