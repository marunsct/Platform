// SPDX-License-Identifier: Apache-2.0
// What a fresh installation needs first, on the operator's dashboard until all of it is there.
import { Check, Circle } from "lucide-react";
import { Button, Card, Section } from "../ui";

export interface FirstStep {
  label: string;
  why: string;
  done: boolean;
  run: () => void;
}

export function GettingStarted({ steps }: { steps: FirstStep[] }) {
  if (steps.every((s) => s.done)) return null;
  return (
    <Section title="Getting started">
      <Card>
        <ol className="divide-y divide-border">
          {steps.map((s) => (
            <li key={s.label} className="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-3">
              {s.done ? <Check className="size-4 shrink-0 text-success" aria-hidden /> : <Circle className="size-4 shrink-0 text-fg-subtle" aria-hidden />}
              <span className="min-w-0 flex-1">
                <span className="sr-only">{s.done ? "Done: " : "To do: "}</span>
                <span className={s.done ? "text-fg-muted" : "font-medium text-fg"}>{s.label}</span>
                {s.done ? null : <span className="block text-small text-fg-muted">{s.why}</span>}
              </span>
              {s.done ? null : (
                <Button size="sm" onClick={s.run} aria-label={s.label}>
                  Start
                </Button>
              )}
            </li>
          ))}
        </ol>
      </Card>
    </Section>
  );
}
