// SPDX-License-Identifier: Apache-2.0
// A question the assistant asks, as a card: its choices as radios, checkboxes, a searchable list or a field, by kind
// and number. The wording and plain labels are the model's, drawn as text only. Once answered it shrinks to a line
// for each question.
import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { Sparkles, X } from "lucide-react";
import { answeredLines } from "./answers";
import type { Ask as Asked, Question } from "./types";
import { Button } from "../ui/Button";
import { Card } from "../ui/Card";
import { Combobox } from "../ui/Combobox";
import { IconButton } from "../ui/IconButton";
import { Field, Input } from "../ui/Input";

const caption = (
  <p className="flex items-center gap-1.5 text-caption font-medium text-fg-muted">
    <Sparkles aria-hidden className="size-3.5 text-accent-text" />
    Question
  </p>
);
const row = "flex min-h-(--control-h-sm) cursor-pointer items-start gap-2.5 py-1 pointer-coarse:min-h-(--row-h)";

/** A number key chooses the option of that number among those with the focus. */
export function numberKeys(e: KeyboardEvent<HTMLElement>) {
  if (!/^[1-9]$/.test(e.key) || e.ctrlKey || e.metaKey || e.altKey) return;
  const options = e.currentTarget.querySelectorAll<HTMLInputElement>("input[type=radio], input[type=checkbox]");
  const option = options[Number(e.key) - 1];
  if (!option) return;
  e.preventDefault();
  option.focus();
  option.click();
}

export function Choices({
  name,
  kind,
  options,
  picked,
  cards,
  disabled,
  onPick,
  onClickOne,
}: {
  name: string;
  kind: "one" | "many";
  options: { value: string; label: string; description?: string }[];
  picked: string[];
  /** Drawn as cards: a few of one. */
  cards?: boolean;
  disabled?: boolean;
  onPick: (values: string[]) => void;
  /** A radio was chosen by a press or a number, not passed over with the arrows. */
  onClickOne?: (value: string) => void;
}) {
  const arrows = useRef(false);
  return (
    <div
      className="flex flex-col gap-1"
      onKeyDown={(e) => {
        arrows.current = e.key.startsWith("Arrow");
        numberKeys(e);
      }}
      onPointerDown={() => (arrows.current = false)}
    >
      {options.map((o) => {
        const on = picked.includes(o.value);
        return (
          <label key={o.value} className={cards ? `${row} rounded-md border px-3 py-2 ${on ? "border-accent bg-accent-subtle" : "border-border-strong"}` : row}>
            <input
              type={kind === "one" ? "radio" : "checkbox"}
              name={name}
              value={o.value}
              checked={on}
              disabled={disabled}
              className="mt-0.5 size-4 shrink-0 accent-accent"
              onChange={() => onPick(kind === "one" ? [o.value] : on ? picked.filter((v) => v !== o.value) : [...picked, o.value])}
              onClick={() => {
                if (!arrows.current) onClickOne?.(o.value);
              }}
            />
            <span className="min-w-0 break-words">
              <span className="font-medium">{o.label}</span>
              {o.description ? <span className="block text-small text-fg-muted">{o.description}</span> : null}
            </span>
          </label>
        );
      })}
    </div>
  );
}

/** What is typed into a choice with more records than it lists, searched on the server once the typing pauses. */
export function useSearch(find: ((q: string) => Promise<void>) | undefined) {
  const [state, setState] = useState<"done" | "busy" | "failed">("done");
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  const asked = useRef(0);
  useEffect(
    () => () => {
      asked.current++;
      clearTimeout(timer.current);
    },
    [],
  );
  if (!find) return {};
  const onSearch = (typed: string) => {
    const mine = ++asked.current;
    clearTimeout(timer.current);
    if (!typed.trim()) return setState("done");
    setState("busy");
    const ended = (how: "done" | "failed") => mine === asked.current && setState(how);
    timer.current = setTimeout(
      () =>
        void find(typed.trim()).then(
          () => ended("done"),
          () => ended("failed"),
        ),
      250,
    );
  };
  return { onSearch, narrow: true, empty: state === "busy" ? "Searching…" : state === "failed" ? "The list could not be searched. Type again to retry." : undefined };
}

/** Several of many: found by typing, each chosen one a chip that can be taken away. */
export function ManyCombobox({
  id,
  label,
  options,
  picked,
  disabled,
  onPick,
  onFind,
}: {
  id?: string;
  label: string;
  options: { value: string; label: string; description?: string }[];
  picked: string[];
  disabled?: boolean;
  onPick: (values: string[]) => void;
  onFind?: (q: string) => Promise<void>;
}) {
  const search = useSearch(onFind);
  return (
    <div className="flex flex-col gap-1.5">
      {picked.length ? (
        <ul aria-label={`Chosen: ${label}`} className="flex flex-wrap gap-1.5">
          {picked.map((v) => {
            const text = options.find((o) => o.value === v)?.label ?? v;
            return (
              <li key={v} className="inline-flex min-w-0 items-center rounded-full border border-border bg-bg-subtle pl-2.5 text-small">
                <span className="truncate">{text}</span>
                <IconButton size="sm" label={`Remove ${text}`} className="rounded-full!" disabled={disabled} onClick={() => onPick(picked.filter((p) => p !== v))}>
                  <X aria-hidden className="size-3.5" />
                </IconButton>
              </li>
            );
          })}
        </ul>
      ) : null}
      <Combobox id={id} aria-label={label} placeholder="Search" disabled={disabled} value="" options={options.filter((o) => !picked.includes(o.value))} onChange={(v) => onPick([...picked, v])} {...search} />
    </div>
  );
}

function OneQuestion({ q, picked, disabled, error, onPick, onClickOne, onFind }: { q: Question; picked: string[]; disabled: boolean; error?: string; onPick: (values: string[]) => void; onClickOne?: (value: string) => void; onFind?: (q: string) => Promise<void> }) {
  const find = q.more ? onFind : undefined;
  const search = useSearch(find);
  const name = useId();
  const options = q.options ?? [];
  const said = error ? (
    <p role="alert" className="text-small text-danger">
      {error}
    </p>
  ) : null;
  if (q.kind === "text") {
    return (
      <Field label={q.question} error={error}>
        {(id) => <Input id={id} type={q.format === "email" ? "email" : "text"} autoComplete="off" disabled={disabled} maxLength={1000} value={picked[0] ?? ""} onChange={(e) => onPick([e.target.value])} />}
      </Field>
    );
  }
  const searched = !!q.more || (q.kind === "one" ? options.length >= 8 : options.length > 7);
  return (
    <fieldset className="flex min-w-0 flex-col gap-1.5">
      <legend className="mb-1.5 font-medium break-words">{q.question}</legend>
      {!searched ? (
        <Choices name={name} kind={q.kind} options={options} picked={picked} cards={q.kind === "one" && options.length <= 4} disabled={disabled} onPick={onPick} onClickOne={onClickOne} />
      ) : q.kind === "one" ? (
        <Combobox aria-label={q.question} placeholder="Search" disabled={disabled} value={picked[0] ?? ""} options={options} onChange={(v) => onPick([v])} {...search} />
      ) : (
        <ManyCombobox label={q.question} options={options} picked={picked} disabled={disabled} onPick={onPick} onFind={find} />
      )}
      {said}
    </fieldset>
  );
}

export function Ask({
  ask,
  picked,
  error,
  answered,
  disabled,
  onPick,
  onSend,
  onElse,
  onChoice,
  onFind,
}: {
  ask: Asked;
  picked: string[][];
  /** Why the server refused the answer; it starts with the header of the question it is about. */
  error?: string;
  /** What followed the question: it is answered, or a newer one was asked. */
  answered?: string;
  disabled: boolean;
  onPick: (picked: string[][]) => void;
  onSend: (picked: string[][]) => void;
  /** "Something else…": the answer is written in the composer. */
  onElse: () => void;
  /** An older server's choice, sent as it reads. */
  onChoice: (choice: string) => void;
  /** Searches the records of question n, and adds what it finds to the question's options. */
  onFind?: (n: number, q: string) => Promise<void>;
}) {
  const questions = ask.questions;
  const [elsewhere, setElsewhere] = useState(false);
  if (!questions?.length) {
    return (
      <div className="flex flex-col gap-2">
        {caption}
        <p className="break-words">{ask.question}</p>
        {ask.choices?.length && answered === undefined ? (
          <div
            role="group"
            aria-label="Choices"
            data-input-card
            className="flex flex-wrap gap-1.5"
            onKeyDown={(e) => {
              const option = /^[1-9]$/.test(e.key) ? e.currentTarget.querySelectorAll("button")[Number(e.key) - 1] : undefined;
              if (!option) return;
              e.preventDefault();
              option.click();
            }}
          >
            {ask.choices.map((c) => (
              <Button key={c} size="sm" disabled={disabled} onClick={() => onChoice(c)} className="h-auto! min-h-(--control-h-sm) text-left whitespace-normal!">
                {c}
              </Button>
            ))}
          </div>
        ) : null}
      </div>
    );
  }
  if (answered !== undefined) {
    return (
      <Card role="group" aria-label="Question, answered" className="flex flex-col gap-1 p-3">
        {caption}
        {answeredLines(questions, answered).map((line, i) => (
          <p key={i} className="text-small break-words text-fg-muted">
            {line}
          </p>
        ))}
      </Card>
    );
  }
  const only = questions.length === 1 ? questions[0]! : undefined;
  // one of a few answers at once
  const atOnce = only?.kind === "one" && !only.more && (only.options?.length ?? 0) <= 4;
  const complete = questions.every((_, i) => picked[i]?.some((v) => v.trim()));
  const set = (i: number, values: string[]) => onPick(questions.map((_, n) => (n === i ? values : (picked[n] ?? []))));
  const about = error ? questions.findIndex((q) => error.toLowerCase().startsWith(q.header.toLowerCase())) : -1;
  return (
    <Card role="group" aria-label="Question" data-input-card className="p-3">
      <form
        noValidate
        className="flex flex-col gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (complete && !disabled) onSend(picked);
        }}
      >
        {caption}
        {questions.map((q, i) => (
          <OneQuestion
            key={i}
            q={q}
            picked={picked[i] ?? []}
            disabled={disabled}
            error={about === i ? error : undefined}
            onPick={(values) => set(i, values)}
            onFind={onFind && ((typed) => onFind(i, typed))}
            onClickOne={atOnce ? (value) => !disabled && onSend([[value]]) : undefined}
          />
        ))}
        {error && about < 0 ? (
          <p role="alert" className="text-small text-danger">
            {error}
          </p>
        ) : null}
        {elsewhere ? <p className="text-small text-fg-muted">Write your answer below and send it.</p> : null}
        <div className="flex flex-wrap items-center gap-2">
          {!atOnce || complete ? (
            <Button type="submit" size="sm" variant="primary" disabled={disabled || !complete}>
              Continue
            </Button>
          ) : null}
          <Button
            size="sm"
            variant="ghost"
            disabled={disabled}
            onClick={() => {
              setElsewhere(true);
              onElse();
            }}
          >
            Something else…
          </Button>
        </div>
      </form>
    </Card>
  );
}
