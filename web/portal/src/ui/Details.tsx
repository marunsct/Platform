// SPDX-License-Identifier: Apache-2.0
import { ChevronRight } from "lucide-react";
import { cx } from "./cx";
import { DescriptionList, type Description } from "./DescriptionList";
import { t } from "../i18n";

/** A record opened below its row: the key facts, and the whole of it as JSON behind "Show JSON". */
export function Details({ id, facts, json, summary = t("Show JSON"), className }: { id?: string; facts: Description[]; json: unknown; summary?: string; className?: string }) {
  return (
    <div id={id} className={cx("flex flex-col gap-2 text-left", className)}>
      {facts.length ? <DescriptionList items={facts} className="rounded-sm border border-border bg-bg-elevated" /> : null}
      <details className="group">
        <summary className="inline-flex cursor-pointer list-none items-center gap-1 rounded-sm text-small font-medium text-accent-text">
          <ChevronRight aria-hidden className="size-3.5 transition-transform group-open:rotate-90" />
          {summary}
        </summary>
        <pre tabIndex={0} className="mt-2 max-h-96 overflow-auto rounded-sm bg-bg-subtle p-3 font-mono text-caption font-normal whitespace-pre-wrap">
          {typeof json === "string" ? json : JSON.stringify(json, null, 2)}
        </pre>
      </details>
    </div>
  );
}
