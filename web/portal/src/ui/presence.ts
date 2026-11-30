// SPDX-License-Identifier: Apache-2.0
import { useLayoutEffect, useState, type RefObject } from "react";

/**
 * Keeps an element on the page while it leaves: present stays true after open turns false until the element's exit
 * animation has ended. Where nothing animates (reduced motion without one, or jsdom) it leaves at once.
 */
export function usePresence(open: boolean, ref: RefObject<Element | null>): { present: boolean; closing: boolean } {
  const [kept, setKept] = useState(open);
  if (open && !kept) setKept(true);
  useLayoutEffect(() => {
    if (open || !kept) return;
    // reading the animations applies the styles first, so the one that leaving starts is among them
    const running = ref.current?.getAnimations?.() ?? [];
    if (!running.length) {
      setKept(false);
      return;
    }
    let current = true;
    void Promise.allSettled(running.map((a) => a.finished)).then(() => current && setKept(false));
    return () => {
      current = false;
    };
  }, [open, kept, ref]);
  return { present: open || kept, closing: !open && kept };
}
