// SPDX-License-Identifier: Apache-2.0
// "Change roles" of an agent: a role per enabled app, as when it is created, starting from what it holds. maturad gives
// and takes one role a request, so what was saved and what was not is told when one of them fails. Loaded when asked for.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { accessChanged, useEnabledApps, type EnabledApp } from "../../app/collections";
import { useApp } from "../../app/context";
import { optimisticList } from "../../app/optimistic";
import { keys, queries } from "../../app/queries";
import { errorText } from "../../app/states";
import type { Agent, Grant } from "../../lib/types";
import { FormDialog, InlineAlert, useToast } from "../../ui";
import { AS_HELD, RolesPart, type RoleChoice } from "./Extras";

interface Step {
  app: EnabledApp;
  /** The role to give; it need not be there when the agent holds it already. */
  give?: string;
  take: Grant[];
}

const and = (words: string[]) => (words.length < 2 ? words.join("") : `${words.slice(0, -1).join(", ")} and ${words.at(-1)}`);

/** What it takes to make the agent hold, in the whole organisation, the chosen role of each app and no other. */
function stepsOf(apps: EnabledApp[], wide: Grant[], choice: RoleChoice): Step[] {
  return apps.flatMap((app) => {
    const role = choice[app.slug];
    if (role === undefined || role === AS_HELD) return [];
    const held = wide.filter((g) => g.app === app.slug);
    const step: Step = { app, take: held.filter((g) => g.role !== role), ...(role && !held.some((g) => g.role === role) ? { give: role } : {}) };
    return step.give || step.take.length ? [step] : [];
  });
}

export function ChangeRoles({ tid, agent, onClose }: { tid: string; agent: Agent; onClose: () => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  // the apps the person touched alone: another's role may change meanwhile, and is then left as it became
  const [choice, setChoice] = useState<RoleChoice>({});
  const [result, setResult] = useState<{ saved: string[]; failed: string[] } | null>(null);
  const apps = useEnabledApps(tid, true);
  const all = useQuery(queries.apps(ep));
  const held = (agent.grants ?? []).filter((g) => g.status === "active");
  const wide = held.filter((g) => !g.workspace_id);
  const workspaces = useQuery({ ...queries.workspaces(ep, tid), enabled: held.length > wide.length });
  const steps = stepsOf(apps.list, wide, choice);

  const value: RoleChoice = {};
  const roles: Record<string, string[]> = {};
  const notes: Record<string, string> = {};
  for (const a of apps.list) {
    const mine = (roles[a.slug] = wide.filter((g) => g.app === a.slug).map((g) => g.role));
    value[a.slug] = choice[a.slug] ?? (mine.length > 1 ? AS_HELD : (mine[0] ?? ""));
    const limited = held.filter((g) => g.app === a.slug && g.workspace_id);
    const where = (g: Grant) => {
      const name = workspaces.data?.find((w) => w.id === g.workspace_id)?.name;
      return `${g.role} in ${name ? `the workspace ${name}` : "one workspace"}`;
    };
    if (limited.length) notes[a.slug] = `Also ${and(limited.map(where))}. ${limited.length > 1 ? "They stay as they are." : "It stays as it is."}`;
  }
  const elsewhere = apps.pending || apps.error ? [] : held.filter((g) => !apps.list.some((a) => a.slug === g.app));

  const save = useMutation({
    mutationFn: async (todo: Step[]) => {
      const saved: string[] = [];
      const failed: string[] = [];
      // the list holds what was saved at once, so that saving again asks for the rest alone
      const now = (change: (grants: Grant[]) => Grant[]) =>
        optimisticList<Agent>(qc, keys.agents(tid), { update: (a) => (a.id === agent.id ? { ...a, grants: change(a.grants ?? []) } : a) });
      for (const { app, give, take } of todo) {
        // first the new role: when it is refused the agent keeps the old one, and does not end with none
        if (give) {
          try {
            const made = await ep.grant(tid, { app: app.slug, user_id: agent.id, role: give });
            await now((gs) => [...gs, made]);
            saved.push(`${give} in ${app.name} given`);
          } catch (e) {
            failed.push(`${give} in ${app.name} was not given: ${errorText(e)}`);
            continue;
          }
        }
        for (const g of take) {
          try {
            await ep.revokeGrant(tid, g.id);
            await now((gs) => gs.filter((x) => x.id !== g.id));
            saved.push(`${g.role} in ${app.name} taken away`);
          } catch (e) {
            failed.push(`${g.role} in ${app.name} was not taken away: ${errorText(e)}`);
          }
        }
      }
      return { saved, failed };
    },
    onSuccess: (r) => {
      if (r.failed.length) return setResult(r);
      toast.success(`Roles of ${agent.name} changed`, "They count from its next token.");
      onClose();
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: keys.agents(tid) });
      accessChanged(qc, tid);
    },
  });

  return (
    <FormDialog
      open
      // what failed is told here, so the dialog stays until all has been answered
      onClose={() => !save.isPending && onClose()}
      title={`Roles of ${agent.name}`}
      description="What it may do in each app, from its next token."
      submitLabel="Save"
      loading={save.isPending}
      disabled={!steps.length}
      onSubmit={() => {
        setResult(null);
        save.mutate(steps);
      }}
    >
      <RolesPart tid={tid} apps={apps.list} pending={apps.pending} error={apps.error} value={value} onChange={(next) => setChoice((c) => ({ ...c, ...Object.fromEntries(Object.entries(next).filter(([slug, role]) => role !== value[slug])) }))} held={roles} notes={notes} />
      {elsewhere.length ? (
        <p className="text-small text-fg-muted">
          It also holds {and(elsewhere.map((g) => `${g.role} in ${all.data?.find((a) => a.slug === g.app)?.name ?? g.app}`))}, which {elsewhere.length > 1 ? "are" : "is"} not enabled here. That stays as it is.
        </p>
      ) : null}
      {result ? (
        <InlineAlert tone="danger" role="alert" title={result.saved.length ? "Not everything was saved" : "Nothing was saved"}>
          {result.failed.map((f) => (
            <p key={f}>Not saved: {f}</p>
          ))}
          {result.saved.length ? <p>Saved: {result.saved.join("; ")}.</p> : null}
        </InlineAlert>
      ) : null}
    </FormDialog>
  );
}
