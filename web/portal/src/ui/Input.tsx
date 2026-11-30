// SPDX-License-Identifier: Apache-2.0
import { createContext, useContext, useId, type ComponentProps, type ReactNode } from "react";
import { ChevronDown } from "lucide-react";
import { cx } from "./cx";

const control =
  "h-(--control-h) w-full rounded-sm border border-border-strong bg-bg-elevated px-2.5 text-body text-fg placeholder:text-fg-subtle " +
  "outline-none transition-shadow focus:border-accent focus:ring-3 focus:ring-ring disabled:opacity-60 " +
  // iOS zooms into a field with smaller text than this
  "pointer-coarse:text-base aria-invalid:border-danger";

interface FieldState {
  id: string;
  describedBy?: string;
  invalid: boolean;
}

const FieldContext = createContext<FieldState | null>(null);

/**
 * What a control inside a Field says about itself: the hint or error that describes it. It applies to the control with
 * the field's id, so that another control beside it is left alone.
 */
export function useFieldProps(props: { id?: string; "aria-describedby"?: string; "aria-invalid"?: ComponentProps<"input">["aria-invalid"] }) {
  const field = useContext(FieldContext);
  if (!field || props.id !== field.id) return {};
  const describedBy = [props["aria-describedby"], field.describedBy].filter(Boolean).join(" ");
  return { "aria-describedby": describedBy || undefined, "aria-invalid": props["aria-invalid"] ?? (field.invalid || undefined) };
}

export function Input({ className, ...rest }: ComponentProps<"input">) {
  return <input className={cx(control, className)} {...rest} {...useFieldProps(rest)} />;
}

export function Select({ className, children, ...rest }: ComponentProps<"select">) {
  return (
    <div className={cx("relative", className)}>
      <select className={cx(control, "appearance-none pr-8")} {...rest} {...useFieldProps(rest)}>
        {children}
      </select>
      <ChevronDown aria-hidden className="pointer-events-none absolute top-1/2 right-2.5 size-3.5 -translate-y-1/2 text-fg-muted" />
    </div>
  );
}

export function Textarea({ className, ...rest }: ComponentProps<"textarea">) {
  return <textarea className={cx(control, "h-auto py-2 pointer-coarse:h-auto", className)} {...rest} {...useFieldProps(rest)} />;
}

/** A labelled form field; the child control gets the generated id, and is described by the hint or the error. */
export function Field({ label, hint, error, children }: { label: string; hint?: ReactNode; error?: string; children: (id: string) => ReactNode }) {
  const id = useId();
  const describedBy = error ? `${id}-error` : hint ? `${id}-hint` : undefined;
  return (
    <div className="flex flex-col gap-1.5">
      <label htmlFor={id} className="text-small font-medium text-fg">
        {label}
      </label>
      <FieldContext.Provider value={{ id, describedBy, invalid: !!error }}>{children(id)}</FieldContext.Provider>
      {error ? (
        <p id={`${id}-error`} role="alert" className="text-small text-danger">
          {error}
        </p>
      ) : hint ? (
        <p id={`${id}-hint`} className="text-small text-fg-muted">
          {hint}
        </p>
      ) : null}
    </div>
  );
}
