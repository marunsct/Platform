// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import { ChevronRight } from "lucide-react";
import { cx } from "./cx";
import { t } from "../i18n";

export interface Crumb {
  label: string;
  /** Renders the link to this step, with the router's Link; the last step is the current page and is never a link. */
  link?: (props: { className: string; children: string }) => ReactNode;
}

export function Breadcrumbs({ items, className }: { items: Crumb[]; className?: string }) {
  const link = "truncate rounded-sm text-fg-muted hover:text-fg hover:underline";
  return (
    <nav aria-label={t("Breadcrumb")} className={cx("min-w-0", className)}>
      <ol className="flex min-w-0 items-center gap-1.5 text-small">
        {items.map((c, i) => {
          const current = i === items.length - 1;
          return (
            <li key={i} className="flex min-w-0 items-center gap-1.5">
              {i ? <ChevronRight aria-hidden className="size-3.5 shrink-0 text-fg-subtle" /> : null}
              {!current && c.link ? (
                c.link({ className: link, children: c.label })
              ) : (
                <span aria-current={current ? "page" : undefined} className={cx("truncate", current ? "font-medium text-fg" : "text-fg-muted")}>
                  {c.label}
                </span>
              )}
            </li>
          );
        })}
      </ol>
    </nav>
  );
}
