// SPDX-License-Identifier: Apache-2.0
// A task's form, written by the server: a few fields in steps, and as its last step the review, where the
// confirmation card takes the fields' place. Continue sends the values, which makes a proposal and changes nothing.
import { useEffect, useId, useRef, type ReactNode } from "react";
import { Plus, X } from "lucide-react";
import { Choices, ManyCombobox, useSearch } from "./Ask";
import type { FormItem } from "./chat";
import type { Action, AskOption, Pair, TaskField } from "./types";
import { Badge } from "../ui/Badge";
import { Button } from "../ui/Button";
import { Card } from "../ui/Card";
import { Checkbox } from "../ui/Choice";
import { Combobox } from "../ui/Combobox";
import { IconButton } from "../ui/IconButton";
import { Field, Input, Select } from "../ui/Input";

const list = <T,>(v: unknown) => (Array.isArray(v) ? (v as T[]) : []);
const word = (v: unknown) => (typeof v === "string" || typeof v === "number" ? String(v) : "");

function optionsOf(f: TaskField, values: Record<string, unknown>): AskOption[] {
  return (f.depends ? f.options_by?.[word(values[f.depends])] : f.options) ?? [];
}

/** A choice with nothing to choose from is left out, unless it must be made. */
const shown = (f: TaskField, values: Record<string, unknown>) => !["one", "many", "pairs"].includes(f.kind) || f.required || optionsOf(f, values).length > 0;

/** What the portal can tell is missing before the server is asked. */
function missing(fields: TaskField[], values: Record<string, unknown>): Record<string, string> {
  const errors: Record<string, string> = {};
  for (const f of fields) {
    const v = values[f.name];
    if (f.kind === "pairs") {
      if (list<Pair>(v).some((p) => p.value && !p.then)) errors[f.name] = `Choose the ${(f.then_label ?? "second value").toLowerCase()} for each.`;
      else if (f.required && !list<Pair>(v).some((p) => p.value)) errors[f.name] = "Add at least one.";
    } else if (f.required && f.kind !== "switch" && (v === undefined || v === null || (typeof v === "string" && !v.trim()) || (Array.isArray(v) && !v.length))) {
      errors[f.name] = "Fill this in.";
    } else if (f.kind === "email" && word(v).trim() && !/^[^\s@]+@[^\s@]+$/.test(word(v).trim())) errors[f.name] = "Enter an email address.";
  }
  return errors;
}

function Pairs({ field, value, disabled, onChange }: { field: TaskField; value: Pair[]; disabled: boolean; onChange: (value: Pair[]) => void }) {
  const options = field.options ?? [];
  const second = field.then_label ?? "Role";
  const free = options.filter((o) => !value.some((p) => p.value === o.value));
  const set = (n: number, p: Pair) => onChange(value.map((old, i) => (i === n ? p : old)));
  return (
    <div className="flex flex-col items-start gap-2">
      {value.map((p, n) => {
        const name = options.find((o) => o.value === p.value)?.label ?? p.value;
        return (
          <div key={n} className="grid w-full grid-cols-[1fr_1fr_auto] items-center gap-2">
            <Select aria-label={`${field.label}, ${n + 1}`} disabled={disabled} value={p.value} onChange={(e) => set(n, { value: e.target.value, then: "" })}>
              <option value="">Choose</option>
              {options
                .filter((o) => o.value === p.value || free.includes(o))
                .map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
            </Select>
            <Select aria-label={`${second} in ${name || n + 1}`} disabled={disabled || !p.value} value={p.then} onChange={(e) => set(n, { ...p, then: e.target.value })}>
              <option value="">{second}</option>
              {(field.options_by?.[p.value] ?? []).map((o) => (
                <option key={o.value} value={o.value}>
                  {o.label}
                </option>
              ))}
            </Select>
            <IconButton size="sm" label={`Remove ${name || "this row"}`} disabled={disabled} onClick={() => onChange(value.filter((_, i) => i !== n))}>
              <X aria-hidden className="size-3.5" />
            </IconButton>
          </div>
        );
      })}
      {free.length ? (
        <Button size="sm" variant="ghost" disabled={disabled} icon={<Plus aria-hidden className="size-3.5" />} onClick={() => onChange([...value, { value: "", then: "" }])}>
          {field.label}
        </Button>
      ) : null}
    </div>
  );
}

function TaskInput({
  field: f,
  values,
  suggested,
  search,
  error,
  disabled,
  onChange,
  onFind,
}: {
  field: TaskField;
  values: Record<string, unknown>;
  suggested: boolean;
  search: string | undefined;
  error: string | undefined;
  disabled: boolean;
  onChange: (value: unknown) => void;
  onFind?: (q: string) => Promise<void>;
}) {
  const name = useId();
  const find = f.more ? onFind : undefined;
  const typing = useSearch(find);
  const value = values[f.name];
  const found = optionsOf(f, values);
  // a choice that need not be made can be taken back
  const options = f.kind === "one" && !f.required && found.length ? [{ value: "", label: "None" }, ...found] : found;
  const tag = suggested ? <Badge tone="accent">Suggested</Badge> : null;
  // what the assistant looked for comes first among the options
  const needle = search?.trim().toLowerCase();
  const matching = (o: AskOption) => !!needle && `${o.label} ${o.description ?? ""}`.toLowerCase().includes(needle);
  const ordered = needle ? [...options.filter(matching), ...options.filter((o) => !matching(o))] : options;
  const looked = search && !word(value) ? `The assistant looked for “${search}”.` : "";
  const hint = [looked, f.help].filter(Boolean).join(" ") || undefined;

  if (f.kind === "text" || f.kind === "email" || f.kind === "number" || f.kind === "date") {
    return (
      <div className="flex flex-col gap-1">
        <Field label={f.label} hint={hint} error={error}>
          {(id) => (
            <Input
              id={id}
              type={f.kind}
              autoComplete="off"
              disabled={disabled}
              required={f.required}
              maxLength={f.max_length}
              min={f.min}
              max={f.max}
              value={word(value)}
              onChange={(e) => onChange(f.kind === "number" && e.target.value !== "" ? Number(e.target.value) : e.target.value)}
            />
          )}
        </Field>
        {tag}
      </div>
    );
  }
  if (f.kind === "switch") {
    return (
      <div className="flex flex-col items-start gap-1">
        <Checkbox label={f.label} description={f.help} disabled={disabled} checked={value === true} onChange={(e) => onChange(e.target.checked)} />
        {tag}
        {error ? (
          <p role="alert" className="text-small text-danger">
            {error}
          </p>
        ) : null}
      </div>
    );
  }
  let control: ReactNode;
  if (f.kind === "pairs") control = <Pairs field={f} value={list<Pair>(value)} disabled={disabled} onChange={onChange} />;
  else if (!options.length) control = <p className="text-small text-fg-muted">{f.depends ? "Make the choice above first." : "There is nothing to choose from."}</p>;
  else if (f.kind === "many") {
    control =
      options.length > 7 || f.more ? (
        <ManyCombobox label={f.label} options={ordered} picked={list<string>(value)} disabled={disabled} onPick={onChange} onFind={find} />
      ) : (
        <Choices name={name} kind="many" options={ordered} picked={list<string>(value)} disabled={disabled} onPick={onChange} />
      );
  } else if (options.length >= 8 || f.more) {
    control = <Combobox aria-label={f.label} placeholder="Search" disabled={disabled} options={ordered} value={word(value)} onChange={onChange} {...typing} />;
  } else {
    control = <Choices name={name} kind="one" options={ordered} picked={word(value) ? [word(value)] : []} cards={options.length <= 4} disabled={disabled} onPick={(v) => onChange(v[0])} />;
  }
  return (
    <fieldset className="flex min-w-0 flex-col gap-1.5">
      <legend className="mb-1.5 text-small font-medium">
        {f.label} {tag}
      </legend>
      {hint ? <p className="text-small text-fg-muted">{hint}</p> : null}
      {control}
      {error ? (
        <p role="alert" className="text-small text-danger">
          {error}
        </p>
      ) : null}
    </fieldset>
  );
}

function Stepper({ steps, at }: { steps: string[]; at: number }) {
  return (
    <ol aria-label="Steps" className="flex flex-wrap gap-x-2 text-caption text-fg-muted">
      {steps.map((s, i) => (
        <li key={i} aria-current={i === at ? "step" : undefined} className={i === at ? "font-semibold text-fg" : undefined}>
          {i + 1} {s}
        </li>
      ))}
    </ol>
  );
}

export function TaskForm({
  item,
  proposal,
  disabled,
  onChange,
  onSubmit,
  onCancel,
  onFind,
  review,
}: {
  item: FormItem;
  /** The latest proposal made from this form. */
  proposal: Action | undefined;
  disabled: boolean;
  onChange: (change: Partial<FormItem>) => void;
  onSubmit: () => void;
  onCancel: () => void;
  /** Searches the records of a field and adds what it finds to its options; with parent, loads those that parent brings. */
  onFind?: (field: TaskField, q: string, parent?: string) => Promise<void>;
  /** The proposal's card. edit says whether the fields may be shown again, and whether a proposal still waits. */
  review: ((edit: "waiting" | "decided" | undefined) => ReactNode) | undefined;
}) {
  const { form, values, errors } = item;
  const steps = form.steps;
  const at = Math.min(item.step, steps.length - 1);
  const step = steps[at];
  const names = [...steps.map((s) => s.title), "Review"];
  const reviewing = !item.editing && !!review;
  const fields = useRef<HTMLDivElement>(null);
  const reviewed = useRef<HTMLDivElement>(null);
  // a form the person started, or a step they moved to, gets the focus
  useEffect(() => {
    if (!item.focus) return;
    const card = fields.current;
    (card?.querySelector<HTMLElement>("[data-autofocus]") ?? card?.querySelector<HTMLElement>("input, select, button"))?.focus();
    onChange({ focus: false });
  }, [item.focus, onChange]);
  // after Continue the review has the focus, so that it is read
  const sent = useRef(false);
  useEffect(() => {
    if (!sent.current || !reviewing) return;
    sent.current = false;
    reviewed.current?.focus();
  }, [reviewing, proposal?.id]);

  const head = (here: number) => (
    <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
      <p className="text-caption font-medium text-fg-muted">Form · {form.title}</p>
      <Stepper steps={names} at={here} />
    </div>
  );
  const folded = (text: string) => (
    <p role="group" aria-label={`Form: ${form.title}`} className="rounded-sm bg-bg-muted px-3 py-2 text-small break-words text-fg-muted">
      {text}
    </p>
  );

  if (form.state === "cancelled" && (!proposal || proposal.state === "cancelled")) return folded(`${form.title}: Cancelled. Nothing was changed.`);
  if (reviewing) {
    const state = proposal!.state;
    const waiting = state === "proposed" && Date.parse(proposal!.expires_at) > Date.now();
    // a proposal that ran out of time is not there to be cancelled
    const edit = disabled || form.state === "cancelled" ? undefined : waiting ? "waiting" : state === "proposed" || state === "failed" || state === "expired" ? "decided" : undefined;
    if (state === "cancelled" || state === "expired") return <>{review(edit)}</>;
    return (
      <Card ref={reviewed} tabIndex={-1} role="group" aria-label={`Form: ${form.title}`} className={`fade-in flex flex-col gap-3 p-3 ${proposal!.class === "sensitive" && state === "proposed" ? "border-danger!" : ""}`}>
        {head(steps.length)}
        {review(edit)}
      </Card>
    );
  }
  if (!step || (form.state === "proposed" && !item.editing)) return folded(`${form.title}: sent.`);
  const visible = step.fields.filter((f) => shown(f, values));
  const change = (f: TaskField, value: unknown) => {
    const next = { ...values, [f.name]: value };
    // what depended on the earlier choice no longer fits
    for (const other of steps.flatMap((s) => s.fields)) {
      if (other.depends !== f.name) continue;
      delete next[other.name];
      // a record found by searching came without the choices that depend on it
      if (word(value) && other.source && !other.options_by?.[word(value)]) onFind?.(other, "", word(value)).catch(() => {});
    }
    const rest = { ...errors };
    delete rest[f.name];
    onChange({ values: next, errors: rest, suggested: item.suggested.filter((n) => n !== f.name) });
  };
  return (
    <Card role="group" aria-label={`Form: ${form.title}`} data-input-card className="flex flex-col gap-3 p-3">
      {head(at)}
      {form.description && at === 0 ? <p className="text-small text-fg-muted">{form.description}</p> : null}
      <form
        noValidate
        className="flex flex-col gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (item.busy || disabled) return;
          const wrong = missing(visible, values);
          if (Object.keys(wrong).length) return onChange({ errors: wrong });
          if (at < steps.length - 1) return onChange({ step: at + 1, errors: {}, note: undefined, focus: true });
          sent.current = true;
          onSubmit();
        }}
      >
        <div key={at} ref={fields} className="fade-in flex flex-col gap-3">
          {visible.map((f) => (
            <TaskInput
              key={f.name}
              field={f}
              values={values}
              suggested={item.suggested.includes(f.name)}
              search={form.search?.[f.name]}
              error={errors[f.name]}
              disabled={disabled || !!item.busy}
              onChange={(value) => change(f, value)}
              onFind={onFind && ((q) => onFind(f, q))}
            />
          ))}
        </div>
        {item.note ? (
          <p role="alert" className="text-small break-words text-danger">
            {item.note}
          </p>
        ) : null}
        <div className="flex flex-wrap gap-2">
          {at > 0 ? (
            <Button size="sm" disabled={item.busy} onClick={() => onChange({ step: at - 1, errors: {}, focus: true })}>
              Back
            </Button>
          ) : null}
          <Button type="submit" size="sm" variant="primary" loading={item.busy} disabled={disabled} data-autofocus={item.suggested.length ? true : undefined}>
            Continue
          </Button>
          <Button size="sm" variant="ghost" disabled={item.busy} onClick={onCancel}>
            Cancel
          </Button>
        </div>
      </form>
    </Card>
  );
}
