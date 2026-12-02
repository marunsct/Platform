// SPDX-License-Identifier: Apache-2.0
import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { cx } from "./cx";
import { FLOATING, useFloating, type Placement } from "./floating";
import { usePresence } from "./presence";

export interface PopoverTrigger {
  open: boolean;
  toggle: () => void;
  /** Spread onto the trigger button. */
  props: { "aria-haspopup": "dialog"; "aria-expanded": boolean; "aria-controls"?: string; onClick: () => void };
}

/**
 * A small panel beside its trigger. Opening it moves the focus inside; Escape closes it and gives the focus back, as
 * does close(); leaving it with Tab or a click outside closes it.
 */
export function Popover({
  trigger,
  children,
  label,
  placement = "bottom-start",
  className,
  panelClassName,
}: {
  trigger: (t: PopoverTrigger) => ReactNode;
  children: ReactNode | ((close: () => void) => ReactNode);
  /** The panel's name. */
  label: string;
  placement?: Placement;
  className?: string;
  panelClassName?: string;
}) {
  const [open, setOpen] = useState(false);
  const id = useId();
  const root = useRef<HTMLDivElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  const opener = useRef<HTMLElement | null>(null);
  const { present, closing } = usePresence(open, panel);
  useFloating(open, root, panel, { placement });
  const close = () => {
    setOpen(false);
    opener.current?.focus();
  };
  const toggle = () => (open ? close() : setOpen(true));
  useLayoutEffect(() => {
    if (!open) return;
    opener.current = Array.from(root.current?.querySelectorAll<HTMLElement>("button, a[href], [tabindex]") ?? []).find((e) => !panel.current?.contains(e)) ?? null;
    const inside = panel.current;
    if (!inside || inside.contains(document.activeElement)) return;
    (inside.querySelector<HTMLElement>("[autofocus], a[href], button:not([disabled]), input, select, textarea, [tabindex]") ?? inside).focus({ preventScroll: true });
  }, [open]);
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => !root.current?.contains(e.target as Node) && setOpen(false);
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [open]);
  return (
    <div
      ref={root}
      className={cx("relative inline-flex", className)}
      onKeyDown={(e) => {
        if (e.key !== "Escape" || !open) return;
        e.preventDefault();
        e.stopPropagation();
        close();
      }}
      onBlur={(e) => e.relatedTarget && !e.currentTarget.contains(e.relatedTarget) && setOpen(false)}
    >
      {trigger({ open, toggle, props: { "aria-haspopup": "dialog", "aria-expanded": open, "aria-controls": open ? id : undefined, onClick: toggle } })}
      {present ? (
        <div
          ref={panel}
          id={id}
          role="dialog"
          aria-label={label}
          aria-hidden={closing || undefined}
          inert={closing}
          data-closing={closing || undefined}
          tabIndex={-1}
          style={FLOATING}
          className={cx("pop z-50 w-max max-w-80 overflow-y-auto rounded-md bg-bg-elevated p-3 text-left text-body font-normal text-fg shadow-2", panelClassName)}
        >
          {typeof children === "function" ? children(close) : children}
        </div>
      ) : null}
    </div>
  );
}
