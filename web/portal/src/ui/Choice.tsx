// SPDX-License-Identifier: Apache-2.0
// Choices: a checkbox, an on-off switch and a set of radio cards.
import { useId, type ComponentProps, type ReactNode } from "react";
import { cx } from "./cx";

export interface CheckboxProps extends Omit<ComponentProps<"input">, "type"> {
  label: ReactNode;
  description?: ReactNode;
}

export function Checkbox({ label, description, className, id, ...rest }: CheckboxProps) {
  const generated = useId();
  const own = id ?? generated;
  return (
    <div className={cx("flex items-start gap-2.5", className)}>
      <input id={own} type="checkbox" className="mt-0.5 size-4 shrink-0 accent-accent disabled:opacity-60" aria-describedby={description ? `${own}-description` : undefined} {...rest} />
      <div className="min-w-0">
        <label htmlFor={own} className="text-body text-fg">
          {label}
        </label>
        {description ? (
          <p id={`${own}-description`} className="text-small text-fg-muted">
            {description}
          </p>
        ) : null}
      </div>
    </div>
  );
}

export interface SwitchProps {
  label: ReactNode;
  description?: ReactNode;
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  className?: string;
}

/** A setting that is on or off and takes effect at once. Space and Enter turn it. */
export function Switch({ label, description, checked, onChange, disabled, className }: SwitchProps) {
  const id = useId();
  return (
    <div className={cx("flex items-start justify-between gap-4", className)}>
      <div className="min-w-0">
        <label id={`${id}-label`} htmlFor={id} className="text-body font-medium text-fg">
          {label}
        </label>
        {description ? (
          <p id={`${id}-description`} className="text-small text-fg-muted">
            {description}
          </p>
        ) : null}
      </div>
      <button
        id={id}
        type="button"
        role="switch"
        aria-checked={checked}
        aria-labelledby={`${id}-label`}
        aria-describedby={description ? `${id}-description` : undefined}
        disabled={disabled}
        onClick={() => onChange(!checked)}
        className={cx(
          "relative inline-flex h-6 w-10 shrink-0 rounded-full border transition-colors disabled:opacity-50",
          checked ? "border-accent bg-accent" : "border-border-strong bg-bg-muted",
        )}
      >
        <span aria-hidden className={cx("absolute top-0.5 left-0.5 size-4.5 rounded-full transition-transform", checked ? "translate-x-4 bg-accent-fg" : "bg-border-strong")} />
      </button>
    </div>
  );
}

export interface RadioCard<V extends string> {
  value: V;
  label: ReactNode;
  description?: ReactNode;
  disabled?: boolean;
}

export interface RadioCardsProps<V extends string> {
  /** The question the cards answer: the group's name. */
  label: string;
  hideLabel?: boolean;
  options: RadioCard<V>[];
  value: V;
  onChange: (value: V) => void;
  disabled?: boolean;
  className?: string;
}

/** One of a few choices, each with room to say what it means. Native radios, so arrow keys move between them. */
export function RadioCards<V extends string>({ label, hideLabel, options, value, onChange, disabled, className }: RadioCardsProps<V>) {
  const id = useId();
  return (
    <fieldset disabled={disabled} className={cx("min-w-0 disabled:opacity-60", className)}>
      <legend className={hideLabel ? "sr-only" : "mb-1.5 text-small font-medium text-fg"}>{label}</legend>
      <div className="grid gap-2 sm:grid-cols-[repeat(auto-fit,minmax(12rem,1fr))]">
        {options.map((o) => (
          <div
            key={o.value}
            className={cx("relative flex items-start gap-2.5 rounded-md border p-3", value === o.value ? "border-accent bg-accent-subtle" : "border-border-strong bg-bg-elevated")}
          >
            <input
              id={`${id}-${o.value}`}
              type="radio"
              name={id}
              value={o.value}
              checked={value === o.value}
              disabled={o.disabled}
              onChange={() => onChange(o.value)}
              aria-describedby={o.description ? `${id}-${o.value}-description` : undefined}
              // above the label's cover, so that the radio itself takes a click on it
              className="relative z-[1] mt-0.5 size-4 shrink-0 accent-accent"
            />
            <div className="min-w-0">
              {/* the label covers the card, so a click anywhere on it chooses */}
              <label htmlFor={`${id}-${o.value}`} className="text-body font-medium text-fg after:absolute after:inset-0">
                {o.label}
              </label>
              {o.description ? (
                <p id={`${id}-${o.value}-description`} className={cx("text-small", value === o.value ? "text-fg" : "text-fg-muted")}>
                  {o.description}
                </p>
              ) : null}
            </div>
          </div>
        ))}
      </div>
    </fieldset>
  );
}
