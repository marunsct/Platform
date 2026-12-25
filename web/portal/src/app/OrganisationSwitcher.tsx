// SPDX-License-Identifier: Apache-2.0
// The switcher at the top of the rail: the person's own organisations, found by typing, and Installation for
// operators. Its list follows the combobox-with-listbox pattern: arrow keys, Home, End, Enter, Escape.
import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { Link, useMatches, useNavigate } from "@tanstack/react-router";
import { Building2, Check, ChevronsUpDown, LayoutGrid, LayoutList, Plus, Server } from "lucide-react";
import { matching, pageIn, SEARCH_ABOVE } from "./organisations";
import { externalPortal } from "./portalAddress";
import { rememberTenant } from "./theme";
import { TenantStatus } from "../operator/status";
import { cx, Input, Seal } from "../ui";
import type { MyTenant } from "../lib/types";
import { t } from "../i18n";

const action = "flex min-h-(--control-h) w-full items-center gap-2 rounded-sm px-2 text-left text-body text-fg-muted hover:bg-bg-muted hover:text-fg [&_svg]:size-4 [&_svg]:shrink-0";

export interface SwitcherProps {
  list: MyTenant[];
  /** The organisation the page is about. */
  tid: string;
  /** What the button says. */
  name: string;
  /** The person's role there, under the name. */
  role?: string;
  /** The rail is folded: the button shows the seal alone. */
  collapsed?: boolean;
  installation: boolean;
  operator: boolean;
  onCreate?: () => void;
}

export function OrganisationSwitcher({ list, tid, name, role, collapsed, installation, operator, onCreate }: SwitcherProps) {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const navigate = useNavigate();
  const close = () => setOpen(false);
  const current = installation ? undefined : list.find((org) => org.id === tid);
  const own = current && externalPortal(current);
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
        type="button"
        onClick={() => setOpen((o) => !o)}
        aria-expanded={open}
        aria-haspopup="dialog"
        className={cx(
          "flex min-h-11 w-full items-center gap-2 rounded-sm border border-rail-border text-left hover:bg-rail-hover",
          collapsed ? "justify-center px-0" : "px-2",
        )}
      >
        <Seal name={name} id={installation ? "installation" : tid || name}>
          {installation ? <Server /> : undefined}
        </Seal>
        <span className={collapsed ? "sr-only" : "min-w-0 flex-1 py-1"}>
          <span className="block truncate text-body font-medium text-rail-fg">{name}</span>
          {role ? <span className="block truncate text-caption font-normal text-rail-fg-muted">{t(role)}</span> : null}
        </span>
        {collapsed ? null : <ChevronsUpDown className="size-3.5 shrink-0 text-rail-fg-muted" aria-hidden />}
      </button>
      {open ? (
        <div
          role="dialog"
          aria-label={t("Switch organisation")}
          // a surface above the rail: the page's own focus colour, not the rail's
          className="fade-in absolute top-full left-0 z-40 mt-1 flex w-full min-w-56 flex-col gap-1 rounded-md bg-bg-elevated p-1 text-fg shadow-2 [&_:focus-visible]:outline-accent"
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
                {t("Installation")}
              </button>
              <div className="h-px bg-border" />
            </>
          ) : null}
          <OrganisationList list={list} current={installation ? "" : tid} onChosen={close} />
          <div className="h-px bg-border" />
          {/* the organisation's portal for its members: Matura's, or its own */}
          {own ? (
            <a href={own} rel="noopener noreferrer" onClick={close} className={action}>
              <LayoutGrid aria-hidden />
              {t("Open the portal")}
            </a>
          ) : current ? (
            <Link to="/o/$slug" params={{ slug: current.slug }} onClick={close} className={action}>
              <LayoutGrid aria-hidden />
              {t("Open the portal")}
            </Link>
          ) : null}
          <Link to="/organisations" onClick={close} className={action}>
            <LayoutList aria-hidden />
            {t("All organisations")}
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
              {t("Create organisation")}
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
  const [typed, setTyped] = useState("");
  const [active, setActive] = useState(() => Math.max(0, list.findIndex((org) => org.id === current)));
  const id = useId();
  const searchable = list.length > SEARCH_ABOVE;
  const shown = matching(list, typed);
  const at = Math.min(active, shown.length - 1);
  const option = (org: MyTenant) => `${id}-${org.id}`;
  const focus = useRef<HTMLInputElement & HTMLUListElement>(null);
  useEffect(() => focus.current?.focus(), []);
  const activeId = shown[at] ? option(shown[at]) : undefined;
  useEffect(() => {
    if (activeId) document.getElementById(activeId)?.scrollIntoView?.({ block: "nearest" });
  }, [activeId]);

  const choose = (org: MyTenant) => {
    onChosen();
    rememberTenant(org.id);
    // from an organisation's home, a member of the one chosen lands on its portal; any other page stays the same page
    if (org.tenant_role === "member" && !/^\/t\/\$tid\/./.test(routeId)) {
      const own = externalPortal(org);
      if (own) location.assign(own);
      else void navigate({ to: "/o/$slug", params: { slug: org.slug } });
      return;
    }
    void navigate({ to: pageIn(org, routeId) as "/t/$tid", params: { tid: org.id } });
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

  if (list.length === 0) return <p className="px-2 py-1.5 text-xs text-fg-muted">{t("You are not a member of any organisation yet.")}</p>;
  return (
    <>
      {searchable ? (
        <>
          <Input
            ref={focus}
            role="combobox"
            aria-label={t("Search organisations")}
            aria-expanded="true"
            aria-controls={id}
            aria-activedescendant={activeId}
            aria-autocomplete="list"
            autoComplete="off"
            placeholder={t("Search organisations")}
            value={typed}
            onChange={(e) => {
              setTyped(e.target.value);
              setActive(0);
            }}
            onKeyDown={onKeyDown}
          />
          <p role="status" className={shown.length ? "sr-only" : "px-2 py-1.5 text-xs text-fg-muted"}>
            {shown.length ? t("Organisations shown: {n}", { n: shown.length }) : t("No organisation matches your search.")}
          </p>
        </>
      ) : null}
      <ul
        id={id}
        ref={searchable ? undefined : focus}
        role="listbox"
        aria-label={t("Organisations")}
        tabIndex={searchable ? -1 : 0}
        aria-activedescendant={searchable ? undefined : activeId}
        onKeyDown={searchable ? undefined : onKeyDown}
        hidden={!shown.length}
        className="max-h-72 overflow-y-auto rounded outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        {shown.map((org, i) => (
          <li
            key={org.id}
            id={option(org)}
            role="option"
            aria-selected={i === at}
            aria-current={org.id === current ? "true" : undefined}
            onClick={() => choose(org)}
            // the pointer moves the active entry, without scrolling the list under it
            onMouseMove={() => i !== at && setActive(i)}
            onMouseDown={(e) => e.preventDefault()} // focus stays where typing happens
            className={cx("flex min-h-(--control-h) cursor-pointer items-center gap-2 rounded-sm px-2 py-1 text-body", i === at ? "bg-bg-muted text-fg" : "text-fg-muted", org.id === current && "font-medium text-fg")}
          >
            {org.id === current ? <Check className="size-4 shrink-0" aria-hidden /> : <Building2 className="size-4 shrink-0" aria-hidden />}
            <span className="min-w-0 flex-1 truncate">{org.name}</span>
            {org.status !== "active" ? <TenantStatus status={org.status} /> : null}
            <span className="text-caption font-normal text-fg-muted">{t(org.tenant_role)}</span>
          </li>
        ))}
      </ul>
    </>
  );
}
