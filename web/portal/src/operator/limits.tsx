// SPDX-License-Identifier: Apache-2.0
// The form for the limits Matura enforces, of a plan or of one tenant's overrides. A plan and a tenant's overrides are
// saved whole, so a change is applied to what is stored now: keys the form does not show (features, meters, Postgres
// limits, an app's own), and fields nobody touched, stay as they are.
import { Field, Input, Select } from "../ui";

export type RawLimits = Record<string, unknown>;

const counts = [
  ["max_members", "Members"],
  ["max_workspaces", "Workspaces"],
  ["max_agents", "Agents"],
  ["max_invitations_per_day", "Invitations a day"],
] as const;

type Count = (typeof counts)[number][0];

export type LimitsForm = Record<Count, string> & {
  /** "" leaves apps out (a plan: any app; overrides: the plan's), "any" and "list" say which. */
  apps: "" | "any" | "list";
  list: string;
};

export function formOf(l: RawLimits | null | undefined): LimitsForm {
  const apps = Array.isArray(l?.apps) ? (l.apps as string[]) : undefined;
  const number = (k: Count) => (typeof l?.[k] === "number" ? String(l[k]) : "");
  return {
    max_members: number("max_members"),
    max_workspaces: number("max_workspaces"),
    max_agents: number("max_agents"),
    max_invitations_per_day: number("max_invitations_per_day"),
    apps: !apps ? "" : apps.includes("*") ? "any" : "list",
    list: apps?.filter((a) => a !== "*").join(", ") ?? "",
  };
}

const whole = (v: string) => v.trim() === "" || /^(-1|\d{1,9})$/.test(v.trim());

export const validLimits = (f: LimitsForm) => counts.every(([k]) => whole(f[k]));

/** base with the fields that differ between before and after changed. */
export function applyLimits(base: RawLimits, before: LimitsForm, after: LimitsForm): RawLimits {
  const out: RawLimits = { ...base };
  for (const [k] of counts) {
    if (after[k].trim() === before[k].trim()) continue;
    if (after[k].trim() === "") delete out[k];
    else out[k] = Number(after[k]);
  }
  if (after.apps !== before.apps || (after.apps === "list" && after.list !== before.list)) {
    if (after.apps === "") delete out.apps;
    else if (after.apps === "any") out.apps = ["*"];
    else out.apps = after.list.split(/[\s,]+/).filter(Boolean);
  }
  return out;
}

export function LimitFields({ value, onChange, overrides }: { value: LimitsForm; onChange: (f: LimitsForm) => void; overrides?: boolean }) {
  // without a number in the plan, the installation's own limit on invitations holds (MATURA_INVITATIONS_PER_DAY)
  const empty = (k: Count) => (overrides ? "the plan's" : k === "max_invitations_per_day" ? "the installation's" : "no limit");
  return (
    <>
      <div className="grid gap-3 sm:grid-cols-2">
        {counts.map(([k, label]) => (
          <Field key={k} label={`Max ${label.toLowerCase()}`} error={whole(value[k]) ? undefined : "A whole number, or -1."}>
            {(id) => <Input id={id} inputMode="numeric" placeholder={empty(k)} value={value[k]} onChange={(e) => onChange({ ...value, [k]: e.target.value })} />}
          </Field>
        ))}
      </div>
      <p className="-mt-2 text-small text-fg-muted">{overrides ? "Empty: the plan's value. -1: no limit." : "Empty or -1: no limit. Invitations a day: empty is the installation's own limit."}</p>
      <Field label="Apps">
        {(id) => (
          <Select id={id} value={value.apps} onChange={(e) => onChange({ ...value, apps: e.target.value as LimitsForm["apps"] })}>
            {overrides ? <option value="">the plan's</option> : <option value="">any app</option>}
            {overrides || value.apps === "any" ? <option value="any">{overrides ? "any app" : "any app (listed as *)"}</option> : null}
            <option value="list">only these</option>
          </Select>
        )}
      </Field>
      {value.apps === "list" ? (
        <Field label="App slugs" hint="Separated by commas. Empty: no app.">
          {(id) => <Input id={id} value={value.list} onChange={(e) => onChange({ ...value, list: e.target.value })} autoComplete="off" spellCheck={false} />}
        </Field>
      ) : null}
    </>
  );
}
