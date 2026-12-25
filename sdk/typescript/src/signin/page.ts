// SPDX-License-Identifier: Apache-2.0
/** The kit's own page for a refusal, the same in every SDK (contract §13.2; `error_page` in the vectors). */

import { sha256 } from "../bytes.js";
import { ERRORS, type ErrorCode } from "./rules.js";

const STYLE = ":root{color-scheme:light dark}"
  + "body{margin:0;font:1rem/1.5 system-ui,sans-serif;color:#1b1d21;background:#fff}"
  + "main{max-width:30rem;margin:0 auto;padding:15vh 1.25rem 2rem}"
  + "h1{margin:0 0 .5rem;font-size:1.5rem;line-height:1.25}"
  + "p{margin:0 0 1rem}"
  + "ul{margin:0;padding:0;list-style:none}"
  + "a{display:inline-block;padding:.625rem 0;color:#0b57d0}"
  + "@media(prefers-color-scheme:dark){body{color:#e6e8eb;background:#17181b}a{color:#a8c7fa}}";

type Link = readonly [to: string, label: string];
const SIGN_IN: Link = ["/sign-in", "Sign in again"];
const CHOOSE: Link = ["/sign-in?organisation=%40choose", "Choose another organisation"];
/** What may help, by code; every page also leads back to the app. */
const LINKS: Partial<Record<ErrorCode, readonly Link[]>> = {
  not_a_member: [CHOOSE], app_not_enabled: [CHOOSE], tenant_suspended: [CHOOSE], tenant_pending_deletion: [CHOOSE],
  session_too_large: [CHOOSE], access_denied: [SIGN_IN, CHOOSE], forbidden: [CHOOSE, SIGN_IN],
};

const ENTITIES: Record<string, string> = { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" };
const escapeHtml = (s: string): string => s.replace(/[&<>"']/g, (c) => ENTITIES[c]!);

export async function errorPageHeaders(): Promise<Record<string, string>> {
  const hash = btoa(String.fromCharCode(...await sha256(STYLE)));
  return {
    "Content-Type": "text/html; charset=utf-8",
    "Content-Security-Policy":
      `default-src 'none'; style-src 'sha256-${hash}'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`,
    "X-Frame-Options": "DENY",
    "Referrer-Policy": "no-referrer", // the address of a callback holds a code
  };
}

export function errorPageHtml(code: ErrorCode, prefix: string, portalUrl: string | null): string {
  const [status, text] = ERRORS[code];
  const heading = status === 403 ? "No access" : "Sign-in failed";
  const links: Link[] = (LINKS[code] ?? [SIGN_IN]).map(([path, label]) => [prefix + path, label]);
  if (code === "no_organisation" && portalUrl) links.unshift([portalUrl, "Open the portal"]);
  links.push(["/", "Back to the app"]);
  const listed = links.map(([to, label]) => `<li><a href="${escapeHtml(to)}">${label}</a></li>\n`).join("");
  return `<!doctype html>\n<html lang="en">\n<head>\n<meta charset="utf-8">\n`
    + `<meta name="viewport" content="width=device-width, initial-scale=1">\n`
    + `<title>${heading}</title>\n<style>${STYLE}</style>\n</head>\n<body>\n<main>\n<h1>${heading}</h1>\n`
    + `<p>${escapeHtml(text)}</p>\n<ul>\n${listed}</ul>\n</main>\n</body>\n</html>\n`;
}
