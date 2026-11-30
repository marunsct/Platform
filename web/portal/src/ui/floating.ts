// SPDX-License-Identifier: Apache-2.0
import { useEffect, useLayoutEffect, type CSSProperties, type RefObject } from "react";
import type { Placement } from "@floating-ui/dom";

export type { Placement };

/** What a floating element starts with, until it has been placed. */
export const FLOATING: CSSProperties = { position: "fixed", top: 0, left: 0 };

// The positioning library is not in the entry script: it is fetched once something that can float is on the page, which
// is before anyone has opened it.
let library: typeof import("@floating-ui/dom") | undefined;
const load = () =>
  import("@floating-ui/dom").then((m) => {
    library = m;
    return m;
  });

/**
 * Places a floating element beside its anchor and keeps it there. The position is written through the CSS object model,
 * which the Content-Security-Policy allows (a style attribute in markup it would not).
 */
export function useFloating(
  open: boolean,
  anchor: RefObject<Element | null>,
  floating: RefObject<HTMLElement | null>,
  { placement = "bottom-start", minWidth }: { placement?: Placement; /** At least this wide, and as wide as the anchor. */ minWidth?: number } = {},
) {
  useEffect(() => {
    // a failure is met again, and dealt with, when something opens
    if (!library) void load().catch(() => {});
  }, []);
  useLayoutEffect(() => {
    const from = anchor.current;
    const el = floating.current;
    if (!open || !from || !el) return;
    let current = true;
    let stop: (() => void) | undefined;
    const start = ({ autoUpdate, computePosition, flip, offset, shift, size }: typeof import("@floating-ui/dom")) => {
      if (!current) return;
      const place = () =>
        void computePosition(from, el, {
          strategy: "fixed",
          placement,
          middleware: [
            offset(4),
            flip({ padding: 8 }),
            shift({ padding: 8 }),
            size({
              padding: 8,
              apply({ availableHeight, rects }) {
                el.style.maxHeight = `${Math.max(120, availableHeight)}px`;
                if (minWidth !== undefined) el.style.minWidth = `${Math.max(minWidth, rects.reference.width)}px`;
              },
            }),
          ],
        }).then(({ x, y }) => {
          if (!current) return;
          el.style.left = `${x}px`;
          el.style.top = `${y}px`;
          el.style.removeProperty("opacity");
        });
      stop = autoUpdate(from, el, place);
    };
    if (library) start(library);
    else {
      // not seen in the corner meanwhile; opacity, because what is hidden cannot take the focus
      el.style.opacity = "0";
      void load().then(start, () => el.style.removeProperty("opacity"));
    }
    return () => {
      current = false;
      stop?.();
    };
  }, [open, anchor, floating, placement, minWidth]);
}
