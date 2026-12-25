// SPDX-License-Identifier: Apache-2.0
// The parts of the Agents page's dialogs about apps: the roles a new agent starts with, and the request that gets its
// token. Not loaded on demand: the secret is shown once, and nothing beside it may depend on a further download.
import { useId, useRef } from "react";
import { Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { Check, Copy } from "lucide-react";
import { fullAccess, type EnabledApp } from "../../app/collections";
import { useApp } from "../../app/context";
import { queries } from "../../app/queries";
import { LoadingRows, errorText } from "../../app/states";
import type { AgentWithSecret } from "../../lib/types";
import { Button, InlineAlert, Select, useCopy } from "../../ui";
import { COPY_FAILED } from "../../ui/Copy";

/** The chosen role by app; "" and absent are "No role". */
export type RoleChoice = Record<string, string>;

/** What of the choice can be sent: a role of an app that is enabled here now. */
export const chosenGrants = (apps: EnabledApp[], choice: RoleChoice) =>
  apps.flatMap((a) => (a.roles.some((r) => r.name === choice[a.slug]) ? [{ app: a.slug, role: choice[a.slug]! }] : []));

export function RolesPart({ tid, apps, pending, error, value, onChange }: { tid: string; apps: EnabledApp[]; pending: boolean; error: Error | null; value: RoleChoice; onChange: (value: RoleChoice) => void }) {
  return (
    <fieldset className="flex min-w-0 flex-col gap-2">
      <legend className="mb-2 text-small font-medium text-fg">Roles</legend>
      {error ? (
        <InlineAlert tone="warning">The apps could not be read: {errorText(error)}</InlineAlert>
      ) : apps.length ? (
        <>
          {apps.map((a) => (
            <RoleRow key={a.slug} app={a} value={value[a.slug] ?? ""} onChange={(role) => onChange({ ...value, [a.slug]: role })} />
          ))}
          {apps.some((a) => (a.manifest?.tenancy as { workspace_scoped?: boolean } | undefined)?.workspace_scoped) ? (
            <p className="text-small text-fg-muted">A role chosen here applies in the whole organisation. A role in one workspace only is given through the API.</p>
          ) : null}
        </>
      ) : pending ? (
        <LoadingRows rows={1} />
      ) : (
        <p className="text-small text-fg-muted">
          No app is enabled yet, so there is no role to give. Enable one under{" "}
          <Link to="/t/$tid/apps" params={{ tid }} className="rounded-sm font-medium text-accent-text hover:underline">
            App access
          </Link>
          .
        </p>
      )}
    </fieldset>
  );
}

function RoleRow({ app, value, onChange }: { app: EnabledApp; value: string; onChange: (role: string) => void }) {
  const hint = useId();
  const role = app.roles.find((r) => r.name === value);
  const full = role !== undefined && fullAccess(app, role);
  return (
    <div className="grid grid-cols-[1fr_1.3fr] items-center gap-x-3 gap-y-1">
      <span className="min-w-0 text-body break-words text-fg-muted">{app.name}</span>
      <Select aria-label={`Role in ${app.name}`} aria-describedby={full ? hint : undefined} value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">No role</option>
        {app.roles.map((r) => (
          <option key={r.name} value={r.name}>
            {r.name}
          </option>
        ))}
      </Select>
      {full ? (
        <p id={hint} className="col-start-2 text-small text-warning">
          holds every permission
        </p>
      ) : null}
    </div>
  );
}

/** A value of a form body in a shell command: everything either would read as its own is percent-encoded. */
const form = (v: string) => encodeURIComponent(v).replace(/[!'()*~]/g, (c) => `%${c.charCodeAt(0).toString(16).toUpperCase()}`);

/** "Get a token": built here from the answer the dialog holds. The secret goes nowhere from it. */
export function TokenPart({ tid, agent }: { tid: string; agent: AgentWithSecret }) {
  const { ep } = useApp();
  const tenantApps = useQuery(queries.tenantApps(ep, tid));
  const apps = useQuery(queries.apps(ep));
  if (!agent.token_endpoint) return null;
  const held = (agent.grants ?? []).filter((g) => g.status === "active");
  // no token is issued for an app that is not enabled; when the list cannot be read, any app it has a role in
  const usable = held.filter((g) => !tenantApps.data || tenantApps.data.some((a) => a.app === g.app && a.status === "enabled"));
  // a role for the whole organisation first: one for a workspace counts only there
  const grant = usable.find((g) => !g.workspace_id) ?? usable[0];
  // maturad finds the app by its client id, which only operators are told. With roles in one app none need be named;
  // with more, the slug stands in for it, as it does for every app whose manifest names no client id
  const known = apps.data?.find((a) => a.slug === grant?.app)?.client_id;
  const named = known || (new Set(held.map((g) => g.app)).size > 1 ? grant?.app : undefined);
  return (
    <section aria-label="Get a token" className="flex min-w-0 flex-col gap-2">
      <h3 className="text-small font-medium text-fg">Get a token</h3>
      {held.length && (tenantApps.isPending || apps.isPending) ? (
        <LoadingRows rows={1} />
      ) : grant ? (
        <>
          <Request
            value={[
              `curl -s ${agent.token_endpoint}`,
              "-d grant_type=client_credentials",
              `-d client_id=${form(agent.client_id)}`,
              `-d client_secret=${form(agent.client_secret)}`,
              ...(named ? [`-d matura_app=${form(named)}`] : []),
            ].join(" \\\n  ")}
          />
          {named && !known ? (
            <p className="text-small text-fg-muted">
              <code className="font-mono">matura_app</code> names the app the token is for. If the answer is <code className="font-mono">unknown_audience</code>, ask the app's maker for its client ID and use that.
            </p>
          ) : null}
        </>
      ) : (
        <p className="text-small text-fg-muted">
          {held.length
            ? "Its roles are in apps that are not enabled here, so it gets no token. Enable one under App access first."
            : "It has no role yet, so a token would open nothing. Give it a role through the API, or delete it and create it again with one."}
        </p>
      )}
    </section>
  );
}

function Request({ value }: { value: string }) {
  const { state, copy } = useCopy();
  const text = useRef<HTMLPreElement>(null);
  const onCopy = async () => {
    // without a clipboard the text is selected, to be copied by hand
    if (!(await copy(value)) && text.current) window.getSelection()?.selectAllChildren(text.current);
  };
  return (
    <>
      <div className="flex items-start gap-2">
        <pre ref={text} role="group" tabIndex={0} aria-label="Token request" className="min-w-0 flex-1 rounded-sm bg-bg-subtle p-3 font-mono text-caption font-normal break-words whitespace-pre-wrap text-fg">
          {value}
        </pre>
        <Button aria-label="Copy the token request" onClick={() => void onCopy()} icon={state === "copied" ? <Check aria-hidden className="size-3.5" /> : <Copy aria-hidden className="size-3.5" />} />
      </div>
      {state === "failed" ? <p className="text-small text-warning">{COPY_FAILED}</p> : null}
      <p className="text-small text-fg-muted">
        It contains the secret. The answer's <code className="font-mono">access_token</code> is what the agent sends to the app as <code className="font-mono">Authorization: Bearer</code>. It lasts 5 minutes: ask again when it runs out.
      </p>
    </>
  );
}
