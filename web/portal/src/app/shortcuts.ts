// SPDX-License-Identifier: Apache-2.0
// Keyboard shortcuts. A shortcut is one key ("/", "?"), keys one after the other ("g m"), or "mod+k" (Ctrl, or ⌘ on
// a Mac). Those without a modifier never act while the person types or is in a list or a menu, and can be turned off
// (WCAG 2.1.4). None acts while a dialog is open.
import { useEffect, useRef, useSyncExternalStore } from "react";

const KEY = "matura.portal.shortcuts";
const SEQUENCE_MS = 1500;

let off: boolean | undefined; // read once; the memory serves where storage does not
const listeners = new Set<() => void>();

function read(): boolean {
  try {
    return localStorage.getItem(KEY) === "off";
  } catch {
    return false;
  }
}

/** Whether single-key shortcuts act; stored in this browser. */
export function singleKeys(): boolean {
  return !(off ??= read());
}

export function setSingleKeys(on: boolean) {
  off = !on;
  try {
    if (on) localStorage.removeItem(KEY);
    else localStorage.setItem(KEY, "off");
  } catch {
    // private window: the choice lasts for this page only
  }
  listeners.forEach((l) => l());
}

export function useSingleKeys(): boolean {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => void listeners.delete(l);
    },
    singleKeys,
  );
}

export const isMac = () => typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

const BUSY = 'input, textarea, select, [contenteditable]:not([contenteditable="false"]), [role="combobox"], [role="listbox"], [role="menu"], [role="dialog"]';

/** Runs the shortcuts given while the component is mounted. */
export function useShortcuts(shortcuts: Record<string, (() => void) | undefined>) {
  const latest = useRef(shortcuts);
  latest.current = shortcuts;
  useEffect(() => {
    let first = "";
    let at = 0;
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.repeat || e.isComposing || document.querySelector("dialog[open]")) return;
      const key = e.key.length === 1 ? e.key.toLowerCase() : e.key;
      const run = (name: string) => {
        const action = latest.current[name];
        if (!action) return false;
        e.preventDefault();
        action();
        return true;
      };
      if (e.ctrlKey || e.metaKey) {
        if (!e.altKey && !e.shiftKey) run(`mod+${key}`);
        return;
      }
      if (e.altKey || !singleKeys() || (e.target instanceof Element && e.target.closest(BUSY))) {
        first = "";
        return;
      }
      const sequence = first && Date.now() - at < SEQUENCE_MS ? `${first} ${key}` : "";
      first = "";
      if (sequence && run(sequence)) return;
      if (run(key)) return;
      if (Object.keys(latest.current).some((s) => s.startsWith(`${key} `))) {
        first = key;
        at = Date.now();
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);
}

/** One shortcut, while the component is mounted and enabled. */
export function useShortcut(keys: string, run: () => void, enabled = true) {
  useShortcuts({ [keys]: enabled ? run : undefined });
}
