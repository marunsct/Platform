// SPDX-License-Identifier: Apache-2.0
import { useLayoutEffect, useRef, type HTMLAttributes, type ReactNode, type TdHTMLAttributes, type ThHTMLAttributes } from "react";
import { cx } from "./cx";

/** A box that scrolls is in the Tab order, so that the keyboard can scroll it; one that does not is left out. */
function useKeyboardScroll() {
  const ref = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const box = ref.current;
    if (!box) return;
    const check = () => {
      if (box.scrollWidth > box.clientWidth || box.scrollHeight > box.clientHeight) box.tabIndex = 0;
      else box.removeAttribute("tabindex");
    };
    check();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(check);
    observer.observe(box);
    if (box.firstElementChild) observer.observe(box.firstElementChild); // the rows grow without the box changing
    return () => observer.disconnect();
  }, []);
  return ref;
}

export function Table({ children, className, label, stacked }: { children: ReactNode; className?: string; label?: string; /** Rows become cards on a phone. */ stacked?: boolean }) {
  const box = useKeyboardScroll();
  return (
    <div ref={box} className={cx("overflow-x-auto rounded-md border border-border bg-bg-elevated shadow-soft", className)}>
      {/* roles are said out loud for stacked tables: changing how a table is displayed can take its own away */}
      <table role={stacked ? "table" : undefined} aria-label={label} className={cx("w-full border-collapse text-left text-body", stacked && "stacked")}>
        {children}
      </table>
    </div>
  );
}

export function THead({ children, className }: { children: ReactNode; className?: string }) {
  return <thead className={cx("border-b border-border bg-bg-subtle text-small text-fg-muted", className)}>{children}</thead>;
}

export function Th({ className, children, ...rest }: ThHTMLAttributes<HTMLTableCellElement>) {
  const label = rest["aria-label"];
  return (
    // relative: the hidden words stay inside the cell, and cannot widen the page from a table that scrolls
    <th scope="col" className={cx("relative h-9 px-3 font-medium", className)} {...rest}>
      {/* a column with a name but nothing to show, such as the one of the row actions, still has words in it */}
      {children ?? (label ? <span className="sr-only">{label}</span> : null)}
    </th>
  );
}

export function Tr({ className, ...rest }: HTMLAttributes<HTMLTableRowElement>) {
  return <tr className={cx("border-b border-border last:border-b-0 hover:bg-bg-subtle", className)} {...rest} />;
}

export function Td({ className, ...rest }: TdHTMLAttributes<HTMLTableCellElement>) {
  return <td className={cx("h-(--row-h) px-3 align-middle", className)} {...rest} />;
}
