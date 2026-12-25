// SPDX-License-Identifier: Apache-2.0
// A record as names and values, each value with a copy button when it is one people copy.
import type { ReactNode } from "react";
import { Check, Copy } from "lucide-react";
import { useCopy, COPY_FAILED } from "./Copy";
import { cx } from "./cx";
import { t } from "../i18n";

export interface Description {
  label: string;
  value: ReactNode;
  /** The text a copy button beside the value writes. */
  copy?: string;
  mono?: boolean;
}

export function DescriptionList({ items, className }: { items: Description[]; className?: string }) {
  return (
    <dl className={cx("divide-y divide-border", className)}>
      {items.map((item) => (
        <Row key={item.label} {...item} />
      ))}
    </dl>
  );
}

function Row({ label, value, copy, mono }: Description) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 px-4 py-3">
      <dt className="text-small text-fg-muted">{label}</dt>
      <dd className="flex min-w-0 items-center gap-1.5 text-right text-body text-fg">
        <span className={cx("min-w-0 break-words", mono && "font-mono text-small")}>{value}</span>
        {copy !== undefined ? <CopyButton label={t("Copy {label}", { label })} value={copy} /> : null}
      </dd>
    </div>
  );
}

function CopyButton({ label, value }: { label: string; value: string }) {
  const { state, copy } = useCopy();
  return (
    <>
      <button
        type="button"
        aria-label={label}
        onClick={(e) => {
          // without a clipboard the value beside the button is selected, to be copied by hand
          const text = e.currentTarget.parentElement?.firstElementChild;
          void copy(value).then((done) => {
            if (!done && text) window.getSelection()?.selectAllChildren(text);
          });
        }}
        className="shrink-0 rounded-sm p-1 text-fg-subtle hover:bg-bg-muted hover:text-fg"
      >
        {state === "copied" ? <Check aria-hidden className="size-3.5" /> : <Copy aria-hidden className="size-3.5" />}
      </button>
      {state === "failed" ? <span className="sr-only">{t(COPY_FAILED)}</span> : null}
    </>
  );
}
