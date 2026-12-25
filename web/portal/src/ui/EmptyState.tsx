// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import { cx } from "./cx";
import { Illustration, type IllustrationKind } from "./Illustration";
import { useAssistantOpener } from "../app/assistant";
import { t } from "../i18n";

// what "Ask about this page" puts into the assistant's composer, unsent
const question = (ask: "empty" | "error") => (ask === "empty" ? t("What can I do on this page?") : t("Why can I not see this page?"));

export function EmptyState({
  icon,
  illustration,
  title,
  children,
  action,
  link,
  ask,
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
  /** Offers to ask the assistant about this state, where the assistant is on. */
  ask?: "empty" | "error";
  /** "page" for a state that is the whole page. */
  size?: "section" | "page";
  className?: string;
}) {
  const assistant = useAssistantOpener();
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
      {ask && assistant ? (
        <button type="button" onClick={() => assistant(question(ask))} className="min-h-(--control-h-sm) rounded-sm px-1 text-small text-accent-text hover:underline">
          {t("Ask about this page")}
        </button>
      ) : null}
    </div>
  );
}
