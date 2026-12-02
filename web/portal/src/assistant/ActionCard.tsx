// SPDX-License-Identifier: Apache-2.0
// A proposed change, with the facts the server wrote from the exact request. The model's reason is shown as its own,
// folded below them. Nothing happens until the person confirms; a sensitive change also wants a word typed. Once
// decided, the buttons give way to the outcome.
import { useEffect, useRef, useState } from "react";
import { Check, ChevronRight, ShieldAlert, X } from "lucide-react";
import type { Item } from "./chat";
import { Button } from "../ui/Button";
import { Card } from "../ui/Card";
import { Details } from "../ui/Details";
import { Field, Input } from "../ui/Input";
import { InlineAlert } from "../ui/Alert";

const bar = "flex flex-wrap items-center gap-x-2 gap-y-1 rounded-sm px-3 py-2";

export function ActionCard({
  item,
  busy,
  onConfirm,
  onCancel,
  onAskAgain,
  onEdit,
  onOpen,
  bare,
}: {
  item: Extract<Item, { kind: "action" }>;
  busy: boolean;
  onConfirm: (typed?: string) => void;
  onCancel: () => void;
  onAskAgain: () => void;
  /** Back to the form the proposal came from. */
  onEdit?: () => void;
  /** Opens the page where the result is; left out where the card names none. */
  onOpen?: () => void;
  /** Inside a form's card, which draws the border. */
  bare?: boolean;
}) {
  const { action, note, changed } = item;
  const card = action.card;
  const [typed, setTyped] = useState("");
  const [, setNow] = useState(0);
  const left = Date.parse(action.expires_at) - Date.now();
  const state = action.state === "proposed" && left <= 0 ? "expired" : action.state;
  // the time left is said in minutes: look again when the number changes
  useEffect(() => {
    if (state !== "proposed" || !(left > 0)) return;
    const timer = setTimeout(() => setNow(Date.now()), Math.min(((left - 1) % 60_000) + 1, 2 ** 31 - 1));
    return () => clearTimeout(timer);
  }, [state, left]);
  // after Confirm the outcome is where the focus goes, so that it is read
  const outcome = useRef<HTMLDivElement>(null);
  const pressed = useRef(false);
  useEffect(() => {
    if (!pressed.current || state === "proposed" || state === "executing") return;
    pressed.current = false;
    outcome.current?.focus();
  }, [state]);
  const sensitive = action.class === "sensitive";
  const word = card.confirm || "confirm";
  const ready = !sensitive || typed.trim().toLowerCase() === word.trim().toLowerCase();
  const frame = bare ? "flex flex-col gap-2" : `flex flex-col gap-2 p-3 ${sensitive && state === "proposed" ? "border-danger!" : ""}`;
  const Frame = bare ? "div" : Card;

  if (state === "cancelled" || state === "expired") {
    return (
      <div ref={outcome} tabIndex={-1} role="group" aria-label={`Proposed change: ${card.title}`} className="flex flex-col items-start gap-1.5">
        <p className="w-full rounded-sm bg-bg-muted px-3 py-2 text-small break-words text-fg-muted">
          {card.title} · {state}
        </p>
        {onEdit ? (
          <Button size="sm" onClick={onEdit}>
            Edit and try again
          </Button>
        ) : null}
      </div>
    );
  }
  const minutes = Math.ceil(left / 60_000);
  return (
    <Frame role="group" aria-label={`Proposed change: ${card.title}`} className={frame}>
      <div className="flex flex-wrap items-center justify-between gap-x-3 text-caption text-fg-muted">
        <p className="flex items-center gap-1.5 font-medium">
          {sensitive ? <ShieldAlert aria-hidden className="size-3.5 text-danger" /> : null}
          {state !== "proposed" ? (sensitive ? "Sensitive change" : "Change") : sensitive ? "Sensitive change" : "Change to confirm"}
        </p>
        {state === "proposed" ? <p className={left <= 60_000 ? "font-medium text-warning" : undefined}>{left <= 60_000 ? "expires in under 1 min" : `expires in ${minutes} min`}</p> : null}
      </div>
      <p className="font-semibold break-words">{card.title}</p>
      {card.facts?.length ? (
        <dl className="grid grid-cols-[minmax(0,2fr)_minmax(0,3fr)] gap-x-3 gap-y-1 text-small">
          {card.facts.map((f, i) => (
            <div key={i} className="contents">
              <dt className="break-words text-fg-muted">{f.label}</dt>
              <dd className="break-words">{f.value}</dd>
            </div>
          ))}
        </dl>
      ) : null}
      <p className="text-small break-words text-fg-muted">{card.summary}</p>
      {card.targets?.length && !card.facts?.length ? <p className="text-small break-words">Acts on: {card.targets.join(", ")}</p> : null}
      {card.tainted || card.warning ? (
        <InlineAlert tone="warning">
          {card.warning || "This suggestion came after reading content from your organisation's data. Check that it is what you asked for."}
        </InlineAlert>
      ) : null}
      {card.reason ? (
        <details className="group text-small">
          <summary className="inline-flex min-h-(--control-h-sm) cursor-pointer list-none items-center gap-1 rounded-sm font-medium text-accent-text">
            <ChevronRight aria-hidden className="size-3.5 group-open:rotate-90" />
            Why the assistant suggests this
          </summary>
          <p className="break-words text-fg-muted">
            <span className="font-medium">The assistant's explanation:</span> {card.reason}
          </p>
        </details>
      ) : null}
      <Details summary="Technical details" facts={[{ label: "Request", value: `${card.method} ${card.path}`, mono: true }]} json={card.body ?? "No body"} />
      {state === "proposed" ? (
        <form
          className="flex flex-col gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            if (!ready || busy) return;
            pressed.current = true;
            onConfirm(sensitive ? typed.trim() : undefined);
          }}
        >
          {note ? <p className="text-small font-medium break-words text-danger">{note}</p> : null}
          {sensitive ? (
            <Field label={`Type ${word} to confirm`}>{(id) => <Input id={id} value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" spellCheck={false} />}</Field>
          ) : null}
          <div className="flex flex-wrap gap-2">
            <Button type="submit" size="sm" variant={sensitive ? "danger" : "primary"} loading={busy} disabled={!ready}>
              {card.action || "Confirm"}
            </Button>
            {onEdit ? (
              <Button size="sm" disabled={busy} onClick={onEdit}>
                Edit
              </Button>
            ) : null}
            <Button size="sm" disabled={busy} onClick={onCancel}>
              Cancel
            </Button>
          </div>
        </form>
      ) : (
        <>
          <div ref={outcome} tabIndex={-1} data-outcome className={`${bar} fade-in ${state === "done" ? "bg-success-subtle" : state === "failed" ? "bg-danger-subtle" : "bg-bg-muted"}`}>
            {state === "done" ? <Check aria-hidden className="size-4 shrink-0 text-success" /> : null}
            {state === "failed" || state === "refused" ? <X aria-hidden className="size-4 shrink-0 text-danger" /> : null}
            <p className="font-medium">{state === "done" ? "Done." : state === "failed" ? "Not done." : state === "refused" ? "Refused. Nothing was changed." : "Running…"}</p>
            {state === "done" && onOpen ? (
              <button type="button" onClick={onOpen} className="ml-auto min-h-(--control-h-sm) rounded-sm font-medium text-accent-text hover:underline">
                Open {card.page_title}
              </button>
            ) : null}
            {note ? <p className="w-full text-small break-words">{note}</p> : null}
          </div>
          {changed ? (
            <Button size="sm" className="self-start" onClick={onAskAgain}>
              Propose it again
            </Button>
          ) : state === "failed" && onEdit ? (
            <Button size="sm" className="self-start" onClick={onEdit}>
              Edit and try again
            </Button>
          ) : null}
        </>
      )}
    </Frame>
  );
}
