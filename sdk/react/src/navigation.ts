// SPDX-License-Identifier: Apache-2.0
"use client";

/** Where the page goes. One object, so that a test can see it. */
export const navigation = {
  open: (address: string): void => window.location.assign(address),
  reload: (): void => window.location.reload(),
};

/** The page's own address, to come back to. */
export function here(): string {
  return window.location.pathname + window.location.search;
}

/** Go to a page of this app after something changed. Anything that is no path of it (contract §13.2) reloads the page. */
export function goTo(returnTo: string | undefined): void {
  const path = returnTo?.split("#")[0];
  // the page itself is reloaded: opening its address with a fragment would only scroll
  if (!returnTo || path === here() || !/^\/(?:[!-.0-[\]-~][!-~]*)?$/.test(returnTo)) navigation.reload();
  else navigation.open(returnTo);
}
