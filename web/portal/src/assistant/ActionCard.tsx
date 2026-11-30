// SPDX-License-Identifier: Apache-2.0
// A proposed change, with the facts the server wrote from the exact request. The model's reason is shown as its own,
// below them. Nothing happens until the person confirms; a sensitive change also wants a word typed.
import { useEffect, useState } from "react";
import type { Item } from "./chat";
import { Button } from "../ui/Button";
import { Card } from "../ui/Card";
import { Details } from "../ui/Details";
import { Field, Input } from "../ui/Input";
import { InlineAlert } from "../ui/Alert";

const ENDED = {
  executing: "Running…",
  done: "Done.",
  failed: "Not done.",
  cancelled: "Cancelled. Nothing was changed.",
  expired: "This suggestion has expired. Ask again to get a new one.",
  refused: "Refused. Nothing was changed.",
};

export function ActionCard({
  item,
  busy,
  onConfirm,
  onCancel,
  onAskAgain,
}: {
  item: Extract<Item, { kind: "action" }>;
  busy: boolean;
  onConfirm: (typed?: string) => void;
  onCancel: () => void;
  onAskAgain: () => void;
}) {
  const { action, note, changed } = item;
  const card = action.card;
  const [typed, setTyped] = useState("");
  const [, setNow] = useState(0);
  const left = Date.parse(action.expires_at) - Date.now();
  const state = action.state === "proposed" && left <= 0 ? "expired" : action.state;
  useEffect(() => {
    if (state !== "proposed" || !(left > 0)) return;
    const timer = setTimeout(() => setNow(Date.now()), Math.min(left, 2 ** 31 - 1));
    return () => clearTimeout(timer);
  }, [state, left]);
  const sensitive = action.class === "sensitive";
  const word = card.confirm || "confirm";
  const ready = !sensitive || typed.trim().toLowerCase() === word.trim().toLowerCase();
  return (
    <Card role="group" aria-label={`Proposed change: ${card.title}`} className={`flex flex-col gap-2 p-3 ${sensitive && state === "proposed" ? "border-danger!" : ""}`}>
      <p className="font-medium break-words">{card.title}</p>
      {card.tainted || card.warning ? (
        <InlineAlert tone="warning">
          {card.warning || "This suggestion came after reading content from your organisation's data. Check that it is what you asked for."}
        </InlineAlert>
      ) : null}
      <p className="text-small text-fg-muted">{card.summary}</p>
      {card.targets?.length ? <p className="text-small break-words">Acts on: {card.targets.join(", ")}</p> : null}
      <Details summary="Details" facts={[{ label: "Request", value: `${card.method} ${card.path}`, mono: true }]} json={card.body ?? "No body"} />
      {card.reason ? (
        <p className="text-small break-words text-fg-muted">
          <span className="font-medium">The assistant's explanation:</span> {card.reason}
        </p>
      ) : null}
      {note ? <p className="text-small font-medium break-words text-danger">{note}</p> : null}
      {state === "proposed" ? (
        <form
          className="flex flex-col gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            if (ready && !busy) onConfirm(sensitive ? typed.trim() : undefined);
          }}
        >
          {sensitive ? (
            <Field label={`Type ${word} to confirm`}>{(id) => <Input id={id} value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" spellCheck={false} />}</Field>
          ) : null}
          <div className="flex gap-2">
            <Button type="submit" size="sm" variant={sensitive ? "danger" : "primary"} loading={busy} disabled={!ready}>
              Confirm
            </Button>
            <Button size="sm" disabled={busy} onClick={onCancel}>
              Cancel
            </Button>
          </div>
        </form>
      ) : (
        <p className="text-small font-medium">{ENDED[state]}</p>
      )}
      {changed ? (
        <Button size="sm" className="self-start" onClick={onAskAgain}>
          Propose it again
        </Button>
      ) : null}
    </Card>
  );
}
