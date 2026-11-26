// SPDX-License-Identifier: Apache-2.0
// The switcher at the top of the sidebar: the person's own organisations, found by typing, and Installation for
// operators. Its list follows the combobox-with-listbox pattern: arrow keys, Home, End, Enter, Escape.
import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { Link, useMatches, useNavigate } from "@tanstack/react-router";
import { Building2, Check, ChevronsUpDown, LayoutList, Plus, Server } from "lucide-react";
import { matching, SEARCH_ABOVE } from "./organisations";
import { rememberTenant } from "./theme";
import { TenantStatus } from "../operator/status";
import { cx, Input } from "../ui";
import type { MyTenant } from "../lib/types";

const action = "flex min-h-8 w-full items-center gap-2 rounded px-2 text-left text-[13px] text-fg-muted hover:bg-bg-muted hover:text-fg [&_svg]:size-4 [&_svg]:shrink-0";

export interface SwitcherProps {
  list: MyTenant[];
  /** The organisation the page is about. */
  tid: string;
  /** What the button says. */
  name: string;
  installation: boolean;
  operator: boolean;
  onCreate?: () => void;
}

export function OrganisationSwitcher({ list, tid, name, installation, operator, onCreate }: SwitcherProps) {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const navigate = useNavigate();
  const close = () => setOpen(false);
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => !root.current?.contains(e.target as Node) && close();
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [open]);
  return (
    <div
      ref={root}
      className="relative w-full"
      onKeyDown={(e) => {
        if (e.key !== "Escape" || !open) return;
        e.stopPropagation();
        close();
        trigger.current?.focus();
      }}
      // tabbing out closes it
      onBlur={(e) => e.relatedTarget && !e.currentTarget.contains(e.relatedTarget) && close()}
    >
      <button
        ref={trigger}
        onClick={() => setOpen((o) => !o)}
        aria-expanded={open}
        aria-haspopup="dialog"
        className="flex h-9 w-full items-center gap-2 rounded-md border border-border bg-bg-elevated px-2 text-left hover:bg-bg-muted"
      >
        <span aria-hidden className="inline-flex size-5 shrink-0 items-center justify-center rounded bg-accent text-[10px] font-semibold text-accent-fg">
          {installation ? <Server className="size-3" /> : name.slice(0, 1).toUpperCase()}
        </span>
        <span className="min-w-0 flex-1 truncate text-[13px] font-medium">{name}</span>
        <ChevronsUpDown className="size-3.5 shrink-0 text-fg-subtle" aria-hidden />
      </button>
      {open ? (
        <div
          role="dialog"
          aria-label="Switch organisation"
          className="fade-in absolute top-full left-0 z-40 mt-1 flex w-full min-w-56 flex-col gap-1 rounded-md border border-border bg-bg-elevated p-1 shadow-lg shadow-black/5"
        >
          {operator ? (
            <>
              <button
                type="button"
                aria-current={installation ? "true" : undefined}
                className={cx(action, installation && "font-medium !text-fg")}
                onClick={() => {
                  close();
                  void navigate({ to: "/operator" });
                }}
              >
                {installation ? <Check aria-hidden /> : <Server aria-hidden />}
                Installation
              </button>
              <div className="h-px bg-border" />
            </>
          ) : null}
          <OrganisationList list={list} current={installation ? "" : tid} onChosen={close} />
          <div className="h-px bg-border" />
          <Link to="/organisations" onClick={close} className={action}>
            <LayoutList aria-hidden />
            All organisations
          </Link>
          {onCreate ? (
            <button
              type="button"
              className={action}
              onClick={() => {
                close();
                onCreate();
              }}
            >
              <Plus aria-hidden />
              Create organisation
            </button>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function OrganisationList({ list, current, onChosen }: { list: MyTenant[]; current: string; onChosen: () => void }) {
  const navigate = useNavigate();
  const matches = useMatches();
  const routeId = matches.at(-1)?.routeId ?? "/t/$tid/";
  const section = routeId.startsWith("/t/$tid") ? routeId : "/t/$tid/"; // switching keeps the page
  const [typed, setTyped] = useState("");
  const [active, setActive] = useState(() => Math.max(0, list.findIndex((t) => t.id === current)));
  const id = useId();
  const searchable = list.length > SEARCH_ABOVE;
  const shown = matching(list, typed);
  const at = Math.min(active, shown.length - 1);
  const option = (t: MyTenant) => `${id}-${t.id}`;
  const focus = useRef<HTMLInputElement & HTMLUListElement>(null);
  useEffect(() => focus.current?.focus(), []);
  const activeId = shown[at] ? option(shown[at]) : undefined;
  useEffect(() => {
    if (activeId) document.getElementById(activeId)?.scrollIntoView?.({ block: "nearest" });
  }, [activeId]);

  const choose = (t: MyTenant) => {
    onChosen();
    rememberTenant(t.id);
    void navigate({ to: section as "/t/$tid", params: { tid: t.id } });
  };
  const onKeyDown = (e: KeyboardEvent) => {
    const to = { ArrowDown: (at + 1) % shown.length, ArrowUp: (at - 1 + shown.length) % shown.length, Home: 0, End: shown.length - 1 }[e.key];
    if (to !== undefined) {
      e.preventDefault();
      if (shown.length) setActive(to);
    } else if ((e.key === "Enter" || (e.key === " " && !searchable)) && !e.nativeEvent.isComposing) {
      e.preventDefault();
      if (shown[at]) choose(shown[at]);
    }
  };

  if (list.length === 0) return <p className="px-2 py-1.5 text-xs text-fg-muted">You are not a member of any organisation yet.</p>;
  return (
    <>
      {searchable ? (
        <>
          <Input
            ref={focus}
            role="combobox"
            aria-label="Search organisations"
            aria-expanded="true"
            aria-controls={id}
            aria-activedescendant={activeId}
            aria-autocomplete="list"
            autoComplete="off"
            placeholder="Search organisations"
            value={typed}
            onChange={(e) => {
              setTyped(e.target.value);
              setActive(0);
            }}
            onKeyDown={onKeyDown}
          />
          <p role="status" className={shown.length ? "sr-only" : "px-2 py-1.5 text-xs text-fg-muted"}>
            {shown.length ? `Organisations shown: ${shown.length}` : "No organisation matches your search."}
          </p>
        </>
      ) : null}
      <ul
        id={id}
        ref={searchable ? undefined : focus}
        role="listbox"
        aria-label="Organisations"
        tabIndex={searchable ? -1 : 0}
        aria-activedescendant={searchable ? undefined : activeId}
        onKeyDown={searchable ? undefined : onKeyDown}
        hidden={!shown.length}
        className="max-h-72 overflow-y-auto rounded outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        {shown.map((t, i) => (
          <li
            key={t.id}
            id={option(t)}
            role="option"
            aria-selected={i === at}
            aria-current={t.id === current ? "true" : undefined}
            onClick={() => choose(t)}
            // the pointer moves the active entry, without scrolling the list under it
            onMouseMove={() => i !== at && setActive(i)}
            onMouseDown={(e) => e.preventDefault()} // focus stays where typing happens
            className={cx("flex min-h-8 cursor-pointer items-center gap-2 rounded px-2 py-1 text-[13px]", i === at ? "bg-bg-muted text-fg" : "text-fg-muted", t.id === current && "font-medium text-fg")}
          >
            {t.id === current ? <Check className="size-4 shrink-0" aria-hidden /> : <Building2 className="size-4 shrink-0" aria-hidden />}
            <span className="min-w-0 flex-1 truncate">{t.name}</span>
            {t.status !== "active" ? <TenantStatus status={t.status} /> : null}
            <span className="text-[11px] text-fg-muted">{t.tenant_role}</span>
          </li>
        ))}
      </ul>
    </>
  );
}
