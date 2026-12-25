// SPDX-License-Identifier: Apache-2.0
// Find a page or an action by typing: a dialog holding a combobox and a listbox, with the organisation switcher's
// keyboard model. What can be run is the caller's; so is the keystroke that opens it.
import { useId, useState, type ReactNode } from "react";
import { Search } from "lucide-react";
import { cx } from "./cx";
import { Dialog } from "./Dialog";
import { Kbd } from "./Kbd";
import { useListbox } from "./listbox";
import { Spinner } from "./Spinner";
import { t } from "../i18n";

export interface Command {
  id: string;
  label: string;
  /** The heading the command is listed under; commands of one group are given one after another. */
  group?: string;
  icon?: ReactNode;
  /** The keys that run it elsewhere. */
  keys?: string[];
  /** Further words typing finds it by. */
  keywords?: string;
  /** True for a result a server search already matched: typing does not filter it out. */
  matched?: boolean;
  run: () => void;
}

export interface CommandPaletteProps {
  open: boolean;
  onClose: () => void;
  commands: Command[];
  /** Told what is typed, for searches on the server. */
  onQueryChange?: (query: string) => void;
  /** A search on the server is running. */
  loading?: boolean;
}

export function CommandPalette({ open, onClose, ...rest }: CommandPaletteProps) {
  return (
    <Dialog open={open} onClose={onClose} title={t("Search")} bare variant="palette">
      <Palette onClose={onClose} {...rest} />
    </Dialog>
  );
}

function Palette({ onClose, commands, onQueryChange, loading }: Omit<CommandPaletteProps, "open">) {
  const id = useId();
  const [typed, setTyped] = useState("");
  const words = typed.trim().toLowerCase().split(/\s+/).filter(Boolean);
  const shown = commands.filter((c) => c.matched || words.every((w) => `${c.label} ${c.group ?? ""} ${c.keywords ?? ""}`.toLowerCase().includes(w)));
  const optionId = (i: number) => `${id}-${shown[i]?.id}`;
  const run = (i: number) => {
    onClose();
    shown[i]!.run();
  };
  const list = useListbox({ count: shown.length, onChoose: run, activeId: optionId });
  const groups: { name: string | undefined; from: number; items: Command[] }[] = [];
  shown.forEach((c, i) => {
    const last = groups.at(-1);
    if (last && last.name === c.group) last.items.push(c);
    else groups.push({ name: c.group, from: i, items: [c] });
  });
  return (
    <>
      <div className="flex shrink-0 items-center gap-2.5 border-b border-border px-4">
        <Search aria-hidden className="size-4 shrink-0 text-fg-subtle" />
        <input
          autoFocus
          role="combobox"
          aria-label={t("Search pages and actions")}
          aria-expanded="true"
          aria-controls={id}
          aria-activedescendant={list.activeDescendant}
          aria-autocomplete="list"
          autoComplete="off"
          spellCheck={false}
          placeholder={t("Search pages and actions")}
          value={typed}
          onChange={(e) => {
            setTyped(e.target.value);
            list.setActive(0);
            onQueryChange?.(e.target.value);
          }}
          onKeyDown={list.onKeyDown}
          className="h-12 min-w-0 flex-1 bg-transparent text-base text-fg outline-none placeholder:text-fg-subtle"
        />
        {loading ? <Spinner className="size-4 text-fg-subtle" /> : <Kbd>Esc</Kbd>}
      </div>
      <p role="status" className={shown.length || loading ? "sr-only" : "px-4 py-6 text-center text-body text-fg-muted"}>
        {shown.length ? t("Results shown: {n}", { n: shown.length }) : loading ? t("Searching") : t("No results.")}
      </p>
      <div id={id} role="listbox" aria-label={t("Results")} tabIndex={-1} hidden={!shown.length} className="min-h-0 flex-1 overflow-y-auto p-2">
        {groups.map((g) => (
          <div key={`${g.name}-${g.from}`} role="group" aria-label={g.name ?? t("Commands")}>
            {g.name ? (
              <div aria-hidden className="px-2 pt-2 pb-1 text-caption text-fg-muted">
                {g.name}
              </div>
            ) : null}
            {g.items.map((c, n) => {
              const i = g.from + n;
              return (
                <div
                  key={c.id}
                  id={optionId(i)}
                  role="option"
                  aria-selected={i === list.at}
                  onClick={() => run(i)}
                  onMouseMove={() => i !== list.at && list.setActive(i)}
                  onMouseDown={(e) => e.preventDefault()} // the focus stays where typing happens
                  className={cx("flex min-h-10 cursor-pointer items-center gap-2.5 rounded-sm px-2 text-body text-fg [&_svg]:size-4", i === list.at && "bg-bg-muted")}
                >
                  {c.icon ? <span className="text-fg-subtle">{c.icon}</span> : null}
                  <span className="min-w-0 flex-1 truncate">{c.label}</span>
                  {c.keys ? (
                    <span aria-hidden className="flex gap-1">
                      {c.keys.map((k) => (
                        <Kbd key={k}>{k}</Kbd>
                      ))}
                    </span>
                  ) : null}
                </div>
              );
            })}
          </div>
        ))}
      </div>
    </>
  );
}
