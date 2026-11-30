// SPDX-License-Identifier: Apache-2.0
import { useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { cx } from "./cx";
import { FLOATING, useFloating, type Placement } from "./floating";
import { usePresence } from "./presence";

const ITEMS = '[role="menuitem"]:not([disabled]), [role="menuitemradio"]:not([disabled]), a[href], button:not([disabled])';

/**
 * A menu button. The trigger toggles it; opening it moves the focus inside, where arrows (wrapping), Home, End and
 * typing the first letters move between entries. Escape and choosing close it and give the focus back to the trigger;
 * Tab and a click outside close it. Arrow keys on the trigger open it.
 */
export function Menu({
  trigger,
  children,
  align = "start",
  side = "bottom",
  className,
  label,
}: {
  trigger: (props: { open: boolean; toggle: () => void }) => ReactNode;
  children: (close: () => void) => ReactNode;
  align?: "start" | "end";
  side?: "top" | "bottom";
  className?: string;
  /** The menu's name, where the trigger's does not say enough. */
  label?: string;
}) {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  const opener = useRef<HTMLElement | null>(null);
  const startAtEnd = useRef(false);
  const typed = useRef({ text: "", at: 0 });
  const { present, closing } = usePresence(open, menu);
  const placement: Placement = `${side}-${align}`;
  useFloating(open, root, menu, { placement, minWidth: 176 });

  const items = () => Array.from(menu.current?.querySelectorAll<HTMLElement>(ITEMS) ?? []);
  const findOpener = () => Array.from(root.current?.querySelectorAll<HTMLElement>("button, a[href], [tabindex]") ?? []).find((e) => !menu.current?.contains(e)) ?? null;
  const close = () => {
    setOpen(false);
    // focus that is in the menu, or nowhere, goes back to where it came from
    const at = document.activeElement;
    if (!at || at === document.body || menu.current?.contains(at)) opener.current?.focus();
  };

  useLayoutEffect(() => {
    if (!open) return;
    opener.current = findOpener();
    const list = items();
    list.forEach((item) => (item.tabIndex = -1));
    const first = startAtEnd.current ? list.at(-1) : list[0];
    startAtEnd.current = false;
    (first ?? menu.current)?.focus({ preventScroll: true });
    // only when the menu opens
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => !root.current?.contains(e.target as Node) && setOpen(false);
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault(); // a dialog around the menu stays open
      close();
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
    // close reads refs only
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const onMenuKey = (e: KeyboardEvent) => {
    const list = items();
    const at = list.indexOf(document.activeElement as HTMLElement);
    const to = { ArrowDown: at + 1, ArrowUp: at < 0 ? -1 : at - 1, Home: 0, End: -1 }[e.key];
    if (to !== undefined) {
      e.preventDefault();
      list.at(to % list.length)?.focus();
    } else if (e.key === "Tab") {
      // the browser goes on from the trigger
      opener.current?.focus();
      setOpen(false);
    } else if (e.key.length === 1 && e.key !== " " && !e.ctrlKey && !e.metaKey && !e.altKey) {
      const now = Date.now();
      const text = (now - typed.current.at < 500 ? typed.current.text : "") + e.key.toLowerCase();
      typed.current = { text, at: now };
      // one letter goes on to the next entry that starts with it; more letters may stay on the current one
      const from = text.length === 1 ? at + 1 : Math.max(at, 0);
      const match = list.map((_, i) => list[(from + i) % list.length]!).find((item) => item.textContent?.trim().toLowerCase().startsWith(text));
      match?.focus();
    }
  };

  return (
    <div
      ref={root}
      className={cx("relative", className)}
      onKeyDown={(e) => {
        if (open || (e.key !== "ArrowDown" && e.key !== "ArrowUp") || menu.current?.contains(e.target as Node)) return;
        e.preventDefault();
        startAtEnd.current = e.key === "ArrowUp";
        setOpen(true);
      }}
    >
      {trigger({ open, toggle: () => (open ? close() : setOpen(true)) })}
      {present ? (
        <div
          ref={menu}
          role="menu"
          aria-label={label}
          aria-hidden={closing || undefined}
          inert={closing}
          data-closing={closing || undefined}
          tabIndex={-1}
          onKeyDown={onMenuKey}
          style={FLOATING}
          className="pop z-50 w-max overflow-y-auto rounded-md bg-bg-elevated p-1 text-left shadow-2"
        >
          {children(close)}
        </div>
      ) : null}
    </div>
  );
}

export function MenuItem({
  children,
  onSelect,
  active,
  icon,
  disabled,
  danger,
}: {
  children: ReactNode;
  onSelect: () => void;
  active?: boolean;
  icon?: ReactNode;
  disabled?: boolean;
  danger?: boolean;
}) {
  return (
    <button
      type="button"
      role="menuitem"
      tabIndex={-1}
      disabled={disabled}
      onClick={onSelect}
      onMouseMove={(e) => document.activeElement !== e.currentTarget && e.currentTarget.focus({ preventScroll: true })}
      className={cx(
        "flex min-h-(--control-h) w-full items-center gap-2 rounded-sm px-2 text-left text-body outline-none disabled:opacity-50",
        "hover:bg-bg-muted focus:bg-bg-muted",
        danger ? "text-danger" : active ? "font-medium text-fg" : "text-fg-muted hover:text-fg focus:text-fg",
      )}
    >
      {icon ? <span className={cx("[&_svg]:size-4", !danger && "text-fg-subtle")}>{icon}</span> : null}
      <span className="min-w-0 flex-1 truncate">{children}</span>
    </button>
  );
}

export function MenuLabel({ children }: { children: ReactNode }) {
  return <div className="px-2 pt-1.5 pb-1 text-caption text-fg-muted">{children}</div>;
}

export function MenuSeparator() {
  return <div role="separator" className="my-1 h-px bg-border" />;
}
