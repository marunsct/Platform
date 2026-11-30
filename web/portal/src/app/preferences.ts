// SPDX-License-Identifier: Apache-2.0
// Choices about how the portal looks that are made in two places (the rail and its user menu, and My account): one
// store, so that both show the same. theme.ts keeps them in the browser.
import { useSyncExternalStore } from "react";
import { applyTheme, readRail, readTheme, rememberRail, type ThemeChoice } from "./theme";

const listeners = new Set<() => void>();
const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};
const changed = () => listeners.forEach((l) => l());

// a choice the browser would not keep (a private window): it lasts for this page only
let unkeptRail: boolean | undefined;
let unkeptTheme: ThemeChoice | undefined;

function setTheme(choice: ThemeChoice) {
  applyTheme(choice);
  unkeptTheme = readTheme() === choice ? undefined : choice;
  changed();
}

function setRailCollapsed(collapsed: boolean) {
  rememberRail(collapsed);
  unkeptRail = readRail() === collapsed ? undefined : collapsed;
  changed();
}

export function useThemeChoice(): [ThemeChoice, (choice: ThemeChoice) => void] {
  return [useSyncExternalStore(subscribe, () => unkeptTheme ?? readTheme()), setTheme];
}

/** Whether the navigation rail is folded to its icons. */
export function useRailCollapsed(): [boolean, (collapsed: boolean) => void] {
  return [useSyncExternalStore(subscribe, () => unkeptRail ?? readRail()), setRailCollapsed];
}
