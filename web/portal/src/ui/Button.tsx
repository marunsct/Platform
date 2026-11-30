// SPDX-License-Identifier: Apache-2.0
import type { ButtonHTMLAttributes, ReactNode, Ref } from "react";
import { cx } from "./cx";
import { Spinner } from "./Spinner";

export type Variant = "primary" | "secondary" | "ghost" | "danger" | "danger-ghost";
export type Size = "sm" | "md";

const variants: Record<Variant, string> = {
  primary: "bg-accent text-accent-fg hover:bg-accent-hover border-transparent",
  secondary: "bg-bg-elevated text-fg border-border hover:bg-bg-muted",
  ghost: "bg-transparent text-fg-muted border-transparent hover:bg-bg-muted hover:text-fg",
  danger: "bg-danger text-danger-fg border-transparent hover:bg-danger-hover",
  // a destructive action in a row: red words, no fill
  "danger-ghost": "bg-transparent text-danger border-transparent hover:bg-danger-subtle",
};

const sizes: Record<Size, string> = {
  sm: "h-(--control-h-sm) px-2.5 text-small gap-1.5",
  md: "h-(--control-h) px-3 text-body gap-2",
};

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: Variant;
  size?: Size;
  loading?: boolean;
  icon?: ReactNode;
  ref?: Ref<HTMLButtonElement>;
}

export function Button({ variant = "secondary", size = "md", loading, icon, className, children, disabled, type = "button", ...rest }: ButtonProps) {
  return (
    <button
      type={type}
      disabled={disabled || loading}
      aria-busy={loading || undefined}
      className={cx(
        "press relative inline-flex shrink-0 items-center justify-center rounded-sm border font-medium whitespace-nowrap",
        "disabled:pointer-events-none disabled:opacity-50",
        variants[variant],
        sizes[size],
        className,
      )}
      {...rest}
    >
      {loading ? (
        <>
          {/* the content keeps its place, so the button keeps its width and its name */}
          <span className="inline-flex items-center gap-[inherit] opacity-0">
            {icon}
            {children}
          </span>
          <span className="absolute inset-0 flex items-center justify-center">
            <Spinner className="size-3.5" />
          </span>
        </>
      ) : (
        <>
          {icon}
          {children}
        </>
      )}
    </button>
  );
}
