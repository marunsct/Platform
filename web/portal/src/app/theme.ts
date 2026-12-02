// SPDX-License-Identifier: Apache-2.0
export type ThemeChoice = "light" | "dark" | "system";
const KEY = "matura.portal.theme";

export function readTheme(): ThemeChoice {
  try {
    const v = localStorage.getItem(KEY);
    return v === "light" || v === "dark" ? v : "system";
  } catch {
    return "system";
  }
}

export function applyTheme(choice: ThemeChoice): void {
  if (choice === "system") delete document.documentElement.dataset.theme;
  else document.documentElement.dataset.theme = choice;
  try {
    if (choice === "system") localStorage.removeItem(KEY);
    else localStorage.setItem(KEY, choice);
  } catch {
    // private window: the choice lasts for this page only
  }
}

const LAST_TENANT = "matura.portal.tenant";

export function lastTenant(): string | null {
  try {
    return localStorage.getItem(LAST_TENANT);
  } catch {
    return null;
  }
}

export function rememberTenant(tid: string): void {
  try {
    localStorage.setItem(LAST_TENANT, tid);
  } catch {
    // ignore
  }
}

// the sign-in session in which the person has already opened or been offered their organisations
const CHOSEN_IN = "matura.portal.session";

export function chosenInSession(): string | null {
  try {
    return localStorage.getItem(CHOSEN_IN);
  } catch {
    return null;
  }
}

export function rememberSession(sid: string | undefined): void {
  if (!sid) return;
  try {
    localStorage.setItem(CHOSEN_IN, sid);
  } catch {
    // private window: the person is asked again after a reload
  }
}

const RAIL = "matura.portal.rail";

/** Whether the navigation rail is folded to its icons. */
export function readRail(): boolean {
  try {
    return localStorage.getItem(RAIL) === "collapsed";
  } catch {
    return false;
  }
}

export function rememberRail(collapsed: boolean): void {
  try {
    if (collapsed) localStorage.setItem(RAIL, "collapsed");
    else localStorage.removeItem(RAIL);
  } catch {
    // private window: the choice lasts for this page only
  }
}
