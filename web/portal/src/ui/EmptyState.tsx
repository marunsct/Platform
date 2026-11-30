// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import { cx } from "./cx";
import { Illustration, type IllustrationKind } from "./Illustration";

export function EmptyState({
  icon,
  illustration,
  title,
  children,
  action,
  link,
  size = "section",
  className,
}: {
  icon?: ReactNode;
  /** A small drawing instead of an icon. */
  illustration?: IllustrationKind;
  title: string;
  children?: ReactNode;
  action?: ReactNode;
  /** Where the guide explains this. */
  link?: { href: string; label: string };
  /** "page" for a state that is the whole page. */
  size?: "section" | "page";
  className?: string;
}) {
  return (
    <div className={cx("flex flex-col items-center justify-center gap-2 rounded-md border border-border bg-bg-elevated px-6 text-center shadow-soft", size === "page" ? "py-16" : "py-12", className)}>
      {illustration ? (
        <Illustration kind={illustration} className="mb-2 text-fg-subtle" />
      ) : icon ? (
        <div className="mb-1 flex size-11 items-center justify-center rounded-full bg-bg-subtle text-fg-subtle [&_svg]:size-5">{icon}</div>
      ) : null}
      <p className={cx("text-fg", size === "page" ? "text-display" : "text-body font-medium")}>{title}</p>
      {children ? <div className="max-w-sm text-body text-fg-muted">{children}</div> : null}
      {action ? <div className="mt-2">{action}</div> : null}
      {link ? (
        <a href={link.href} target="_blank" rel="noreferrer" className="rounded-sm text-small text-accent-text hover:underline">
          {link.label}
        </a>
      ) : null}
    </div>
  );
}
