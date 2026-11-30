// SPDX-License-Identifier: Apache-2.0
// Where a link in the model's text may lead: a page of this portal, or a documentation address the server cited.
// Everything else is shown as words only.

const PAGE = /^\/(?:t\/[\w-]+(?:\/[a-z-]+)?|organisations|account|operator(?:\/[a-z]+(?:\/[\w-]+)?)?)?\/?$/;

/** The router's address for a link to a portal page, with the organisation filled in; null for anything else. */
export function portalPath(href: string, tid: string): string | null {
  const path = href.replace("$tid", tid).replace(/^\/portal(?=\/|$)/, "") || "/";
  // "//host" is another site
  return href.startsWith("/") && !path.includes("//") && PAGE.test(path) ? path : null;
}

/** An address that is safe to follow out of the portal. */
export const webAddress = (url: string | undefined): url is string => !!url && /^https?:\/\//i.test(url);
