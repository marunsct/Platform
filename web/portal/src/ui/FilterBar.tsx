// SPDX-License-Identifier: Apache-2.0
// The filters above a list. The caller holds the values, so that they can live in the address: values from the route's
// search, onChange navigating. Searching waits for typing to pause.
import { useEffect, useRef, useState } from "react";
import { Search, X } from "lucide-react";
import { Button } from "./Button";
import { cx } from "./cx";
import { Input, Select } from "./Input";
import { t } from "../i18n";

export const SEARCH_DELAY_MS = 300;

export type FilterField =
  | { type: "search"; name: string; label: string; placeholder?: string }
  | { type: "select"; name: string; label: string; options: { value: string; label: string }[] }
  | { type: "date"; name: string; label: string };

export type FilterValues = Record<string, string | undefined>;

export function FilterBar({
  fields,
  values,
  onChange,
  label = t("Filters"),
  className,
}: {
  fields: FilterField[];
  values: FilterValues;
  /** The new values; a filter that is not set is left out. */
  onChange: (values: Record<string, string>) => void;
  label?: string;
  className?: string;
}) {
  // the newest values and callback, for a search that is sent later
  const latest = useRef({ values, onChange });
  latest.current = { values, onChange };
  const set = (name: string, value: string) => {
    const next = Object.fromEntries(Object.entries({ ...latest.current.values, [name]: value }).filter((e): e is [string, string] => !!e[1]));
    latest.current.onChange(next);
  };
  const filtered = fields.some((f) => values[f.name]);
  return (
    <div role="search" aria-label={label} className={cx("mb-3 flex flex-wrap items-center gap-2", className)}>
      {fields.map((f) =>
        f.type === "search" ? (
          <SearchField key={f.name} label={f.label} placeholder={f.placeholder} value={values[f.name] ?? ""} onChange={(v) => set(f.name, v)} />
        ) : f.type === "select" ? (
          <Select key={f.name} aria-label={f.label} value={values[f.name] ?? ""} onChange={(e) => set(f.name, e.target.value)} className="w-full sm:w-48">
            {f.options.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </Select>
        ) : (
          <label key={f.name} className="flex items-center gap-1.5 text-small text-fg-muted">
            {f.label}
            <Input type="date" value={values[f.name] ?? ""} onChange={(e) => set(f.name, e.target.value)} className="w-40!" />
          </label>
        ),
      )}
      {filtered ? (
        <Button variant="ghost" size="sm" icon={<X aria-hidden className="size-3.5" />} onClick={() => onChange({})}>
          {t("Clear")}
        </Button>
      ) : null}
    </div>
  );
}

function SearchField({ label, placeholder, value, onChange }: { label: string; placeholder?: string; value: string; onChange: (value: string) => void }) {
  const [typed, setTyped] = useState(value);
  const sent = useRef(value);
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  // a value from outside (Clear, the back button) replaces what is typed; the one just sent does not
  useEffect(() => {
    if (value === sent.current) return;
    clearTimeout(timer.current);
    sent.current = value;
    setTyped(value);
  }, [value]);
  useEffect(() => () => clearTimeout(timer.current), []);
  const send = (v: string) => {
    clearTimeout(timer.current);
    sent.current = v.trim();
    onChange(v.trim());
  };
  return (
    <div className="relative w-full sm:max-w-xs">
      <Search aria-hidden className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-fg-subtle" />
      <Input
        aria-label={label}
        placeholder={placeholder}
        autoComplete="off"
        value={typed}
        onChange={(e) => {
          const v = e.target.value;
          setTyped(v);
          clearTimeout(timer.current);
          timer.current = setTimeout(() => send(v), SEARCH_DELAY_MS);
        }}
        onKeyDown={(e) => e.key === "Enter" && send(typed)}
        className="pl-8"
      />
    </div>
  );
}
