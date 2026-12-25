// SPDX-License-Identifier: Apache-2.0
// A choice of one, found by typing: a combobox with a listbox, with the organisation switcher's keyboard model.
import { useId, useRef, useState, type ReactNode } from "react";
import { Check, ChevronsUpDown } from "lucide-react";
import { cx } from "./cx";
import { FLOATING, useFloating } from "./floating";
import { Input, useFieldProps } from "./Input";
import { useListbox } from "./listbox";
import { t } from "../i18n";

export interface ComboboxOption {
  value: string;
  label: string;
  /** A second line, which typing searches too. */
  description?: string;
  avatar?: ReactNode;
  disabled?: boolean;
}

export interface ComboboxProps {
  options: ComboboxOption[];
  value: string;
  onChange: (value: string) => void;
  id?: string;
  "aria-label"?: string;
  placeholder?: string;
  /** What to say when typing matches nothing. */
  empty?: string;
  disabled?: boolean;
  autoFocus?: boolean;
  className?: string;
  /** The options come from a search the caller makes: what is typed, "" once the list closes. */
  onSearch?: (typed: string) => void;
  /** That search is under way: until it answers, the options at hand are narrowed here. */
  loading?: boolean;
  /** The caller adds what it finds to the options and leaves narrowing them to the list. */
  narrow?: boolean;
  /** It found more than the options hold. */
  more?: boolean;
  /** The option of the value, for when the options no longer hold it. */
  chosen?: ComboboxOption;
}

/** The most options in the list at once: further typing brings the others. */
const MOST = 100;

export function Combobox({ options, value, onChange, id, placeholder, empty = t("No matches."), disabled, autoFocus, className, onSearch, loading, narrow, more, chosen: known, ...rest }: ComboboxProps) {
  const own = useId();
  const listId = `${own}-list`;
  const [open, setOpen] = useState(false);
  const [typed, setTyped] = useState<string | null>(null);
  const root = useRef<HTMLDivElement>(null);
  const popup = useRef<HTMLDivElement>(null);
  const chosen = options.find((o) => o.value === value) ?? (known?.value === value ? known : undefined);
  const needle = (typed ?? "").trim().toLowerCase();
  const matching = needle && (!onSearch || loading || narrow) ? options.filter((o) => `${o.label} ${o.description ?? ""}`.toLowerCase().includes(needle)) : options;
  const shown = matching.slice(0, MOST);
  const cut = more || matching.length > MOST;
  const optionId = (i: number) => `${own}-${shown[i]?.value}`;
  const close = () => {
    setOpen(false);
    setTyped(null);
    if (typed) onSearch?.("");
  };
  const choose = (i: number) => {
    onChange(shown[i]!.value);
    // as a select says it: a form around it learns that something was chosen
    root.current?.dispatchEvent(new Event("input", { bubbles: true }));
    close();
  };
  const list = useListbox({ count: shown.length, onChoose: choose, activeId: optionId, disabled: (i) => !!shown[i]?.disabled });
  const show = () => {
    if (open || disabled) return;
    list.setActive(Math.max(0, shown.findIndex((o) => o.value === value)));
    setOpen(true);
  };
  useFloating(open, root, popup, { minWidth: 160 });
  const field = useFieldProps({ id });
  return (
    <div ref={root} className={cx("relative", className)}>
      <Input
        id={id}
        role="combobox"
        aria-label={rest["aria-label"]}
        aria-expanded={open}
        aria-controls={open ? listId : undefined}
        aria-activedescendant={open ? list.activeDescendant : undefined}
        aria-autocomplete="list"
        autoComplete="off"
        spellCheck={false}
        placeholder={placeholder}
        disabled={disabled}
        autoFocus={autoFocus}
        className="pr-8"
        value={typed ?? chosen?.label ?? ""}
        onClick={show}
        onChange={(e) => {
          setTyped(e.target.value);
          onSearch?.(e.target.value);
          setOpen(true);
          list.setActive(0);
        }}
        onBlur={close}
        onKeyDown={(e) => {
          if (e.key === "Escape") {
            if (!open) return;
            // closes the list, not a dialog around it
            e.preventDefault();
            e.stopPropagation();
            close();
          } else if (!open) {
            if (e.key === "ArrowDown" || e.key === "ArrowUp") {
              e.preventDefault();
              show();
            }
          } else if (e.key === "Tab") close();
          // Home and End move the cursor in the field until the list is open, and the active entry while it is
          else list.onKeyDown(e);
        }}
        {...field}
      />
      <ChevronsUpDown aria-hidden className="pointer-events-none absolute top-1/2 right-2.5 size-3.5 -translate-y-1/2 text-fg-muted" />
      {open ? (
        <div ref={popup} style={FLOATING} className="pop z-50 flex flex-col overflow-hidden rounded-md bg-bg-elevated p-1 shadow-2" onMouseDown={(e) => e.preventDefault()}>
          <ul id={listId} role="listbox" aria-label={rest["aria-label"] ?? t("Choices")} hidden={!shown.length} className="max-h-72 min-h-0 overflow-y-auto">
            {shown.map((o, i) => (
              <li
                key={o.value}
                id={optionId(i)}
                role="option"
                aria-selected={i === list.at}
                aria-current={o.value === value ? "true" : undefined}
                aria-disabled={o.disabled || undefined}
                onClick={() => !o.disabled && choose(i)}
                onMouseMove={() => i !== list.at && list.setActive(i)}
                className={cx(
                  "flex min-h-(--control-h) cursor-pointer items-center gap-2.5 rounded-sm px-2 py-1 text-body text-fg",
                  i === list.at && "bg-bg-muted",
                  o.disabled && "cursor-default opacity-50",
                )}
              >
                {o.avatar}
                <span className="min-w-0 flex-1">
                  <span className="block truncate">{o.label}</span>
                  {o.description ? <span className="block truncate text-caption font-normal text-fg-muted">{o.description}</span> : null}
                </span>
                {o.value === value ? <Check aria-hidden className="size-4 shrink-0 text-accent-text" /> : null}
              </li>
            ))}
          </ul>
          {/* the one live region of the kit besides the toasts: it exists only while the list is open */}
          <p role="status" className={shown.length && !cut ? "sr-only" : "px-2 py-1.5 text-small text-fg-muted"}>
            {shown.length ? (cut ? t("The first {n}: type to find others.", { n: shown.length }) : needle ? t("Matches shown: {n}", { n: shown.length }) : "") : loading ? t("Searching…") : empty}
          </p>
        </div>
      ) : null}
    </div>
  );
}
