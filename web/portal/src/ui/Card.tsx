// SPDX-License-Identifier: Apache-2.0
import { useId, type ComponentProps, type ReactNode } from "react";
import { cx } from "./cx";

export function Card({ children, className, ...rest }: ComponentProps<"div">) {
  return (
    <div className={cx("rounded-md border border-border bg-bg-elevated shadow-soft", className)} {...rest}>
      {children}
    </div>
  );
}

/**
 * A part of a page: an h2, perhaps a line about it and its action, and its content. It is a region named by its title,
 * or by label where the name differs.
 */
export function Section({
  title,
  label,
  description,
  action,
  children,
  className,
}: {
  title: ReactNode;
  label?: string;
  description?: ReactNode;
  action?: ReactNode;
  children?: ReactNode;
  className?: string;
}) {
  const id = useId();
  return (
    <section aria-label={label} aria-labelledby={label ? undefined : id} className={cx("flex flex-col gap-3", className)}>
      <div className="flex flex-wrap items-end justify-between gap-x-4 gap-y-2">
        <div className="min-w-0">
          <h2 id={id} className="text-heading text-fg">
            {title}
          </h2>
          {description ? <div className="mt-0.5 text-small text-fg-muted">{description}</div> : null}
        </div>
        {action ? <div className="flex flex-wrap items-center gap-2">{action}</div> : null}
      </div>
      {children}
    </section>
  );
}
