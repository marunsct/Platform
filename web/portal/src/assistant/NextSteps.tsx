// SPDX-License-Identifier: Apache-2.0
// What the server offers next, under the last answer or a change that was made: a task's form, or a page.
import type { NextStep } from "./types";

export function NextSteps({ steps, disabled, onTask, onPage }: { steps: NextStep[]; disabled: boolean; onTask: (id: string) => void; onPage: (path: string) => void }) {
  if (!steps.length) return null;
  return (
    <section aria-label="Next" className="flex flex-col gap-1.5">
      <p aria-hidden className="text-caption font-medium text-fg-muted uppercase">
        Next
      </p>
      <div className="flex flex-wrap gap-1.5">
        {steps.map((s) => (
          <button
            key={`${s.kind} ${s.id}`}
            type="button"
            disabled={s.kind === "task" && disabled}
            onClick={() => (s.kind === "task" ? onTask(s.id) : onPage(s.id))}
            className="press min-h-(--control-h-sm) rounded-full border border-border bg-bg-subtle px-3 py-1 text-left text-small hover:bg-bg-muted disabled:pointer-events-none disabled:opacity-50"
          >
            {s.kind === "task" ? "Do this:" : "Open"} {s.label}
          </button>
        ))}
      </div>
    </section>
  );
}
