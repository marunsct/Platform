// SPDX-License-Identifier: Apache-2.0
import { cloneElement, useEffect, useId, useRef, useState, type ReactElement, type ReactNode } from "react";
import { cx } from "./cx";
import { FLOATING, useFloating, type Placement } from "./floating";

/**
 * Words about a control, shown on hover (after a moment) and on focus (at once). Escape hides them; the pointer can
 * move onto them. The child must be able to take the focus (a button, a link, or an element with tabIndex 0), or
 * keyboard and touch cannot reach the words.
 */
export function Tooltip({
  label,
  children,
  placement = "top",
  describes = true,
  className,
}: {
  label: ReactNode;
  children: ReactElement<{ "aria-describedby"?: string }>;
  placement?: Placement;
  /** False when the words only repeat the control's name, which a screen reader has already said. */
  describes?: boolean;
  className?: string;
}) {
  const [open, setOpen] = useState(false);
  const id = useId();
  const anchor = useRef<HTMLSpanElement>(null);
  const tip = useRef<HTMLSpanElement>(null);
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  useFloating(open, anchor, tip, { placement });
  const later = (value: boolean, ms: number) => {
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setOpen(value), ms);
  };
  const now = (value: boolean) => {
    clearTimeout(timer.current);
    setOpen(value);
  };
  useEffect(() => () => clearTimeout(timer.current), []);
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      // the first Escape hides the words only: a dialog around them stays open
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
    };
    document.addEventListener("keydown", onKey, true);
    return () => document.removeEventListener("keydown", onKey, true);
  }, [open]);
  if (!label) return children;
  return (
    <span
      ref={anchor}
      className={cx("inline-flex", className)}
      onMouseEnter={() => later(true, 300)}
      onMouseLeave={() => later(false, 100)}
      onFocus={() => now(true)}
      onBlur={() => now(false)}
    >
      {describes ? cloneElement(children, { "aria-describedby": open ? id : children.props["aria-describedby"] }) : children}
      {open ? (
        <span
          ref={tip}
          id={id}
          role="tooltip"
          aria-hidden={describes ? undefined : true}
          style={FLOATING}
          className="pop z-60 w-max max-w-72 rounded-sm bg-fg px-2 py-1 text-caption font-medium whitespace-normal text-bg shadow-2"
        >
          {label}
        </span>
      ) : null}
    </span>
  );
}
