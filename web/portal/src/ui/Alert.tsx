// SPDX-License-Identifier: Apache-2.0
import type { HTMLAttributes, ReactNode } from "react";
import { CircleAlert, Info, TriangleAlert } from "lucide-react";
import { cx } from "./cx";

export type AlertTone = "info" | "warning" | "danger";

const tones = {
  info: { box: "bg-accent-subtle", icon: Info, colour: "text-accent-text" },
  warning: { box: "bg-warning-subtle", icon: TriangleAlert, colour: "text-warning" },
  danger: { box: "bg-danger-subtle", icon: CircleAlert, colour: "text-danger" },
};

interface AlertProps extends Omit<HTMLAttributes<HTMLDivElement>, "title"> {
  tone?: AlertTone;
  title?: ReactNode;
  /** Buttons or links that act on what the alert says. */
  actions?: ReactNode;
}

/**
 * A notice inside a page or a dialog. It announces nothing by itself: give role="alert" (or "status") only to one that
 * appears because of something the person just did.
 */
export function InlineAlert({ tone = "info", title, actions, children, className, ...rest }: AlertProps) {
  const { box, icon: Icon, colour } = tones[tone];
  return (
    <div className={cx("flex items-start gap-2.5 rounded-sm px-3 py-2.5 text-small text-fg", box, className)} {...rest}>
      <Icon aria-hidden className={cx("mt-px size-4 shrink-0", colour)} />
      <div className="min-w-0 flex-1">
        {title ? <p className="font-medium">{title}</p> : null}
        {children ? <div>{children}</div> : null}
      </div>
      {actions ? <div className="flex shrink-0 flex-wrap items-center gap-2">{actions}</div> : null}
    </div>
  );
}

/**
 * A notice across the top of the content that stays while its subject lasts. By default it is a region named by label;
 * pass role="note" for a remark. It is never a live region.
 */
export function Banner({ tone = "info", label, title, actions, children, className, role = "region", ...rest }: AlertProps & { label?: string }) {
  const { box, icon: Icon, colour } = tones[tone];
  return (
    <div role={role} aria-label={label} className={cx("mb-4 flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md px-4 py-3 text-body text-fg", box, className)} {...rest}>
      <Icon aria-hidden className={cx("size-4 shrink-0", colour)} />
      <div className="min-w-0 flex-1 basis-48">
        {title ? <p className="font-medium">{title}</p> : null}
        {children ? <div>{children}</div> : null}
      </div>
      {actions ? <div className="flex flex-wrap items-center gap-2">{actions}</div> : null}
    </div>
  );
}
