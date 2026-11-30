// SPDX-License-Identifier: Apache-2.0
// The keyboard model of a list chosen from while the focus stays elsewhere (aria-activedescendant), as the
// organisation switcher does it: arrows that wrap around, Home, End and Enter.
import { useEffect, useState, type KeyboardEvent } from "react";

export function useListbox({ count, onChoose, activeId, disabled = () => false }: { count: number; onChoose: (index: number) => void; activeId: (index: number) => string; disabled?: (index: number) => boolean }) {
  const [active, setActive] = useState(0);
  const at = Math.min(active, count - 1);
  const current = at >= 0 ? activeId(at) : undefined;
  useEffect(() => {
    if (current) document.getElementById(current)?.scrollIntoView?.({ block: "nearest" });
  }, [current]);
  /** The next entry that can be chosen, from `start` going `step`, wrapping around. */
  const from = (start: number, step: 1 | -1) => {
    for (let i = 0; i < count; i++) {
      const next = (((start + step * i) % count) + count) % count;
      if (!disabled(next)) return next;
    }
    return at;
  };
  const onKeyDown = (e: KeyboardEvent) => {
    const to = { ArrowDown: () => from(at + 1, 1), ArrowUp: () => from(at - 1, -1), Home: () => from(0, 1), End: () => from(count - 1, -1) }[e.key];
    if (to) {
      e.preventDefault();
      if (count) setActive(to());
    } else if (e.key === "Enter" && !e.nativeEvent.isComposing) {
      e.preventDefault();
      if (at >= 0 && !disabled(at)) onChoose(at);
    }
  };
  return { at, setActive, activeDescendant: current, onKeyDown };
}
