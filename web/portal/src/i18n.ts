// SPDX-License-Identifier: Apache-2.0
// The portal's words in the person's language (i18n/README.md). The English text is the key, and it is what is shown
// when the language has none. Call t() where something is rendered, never where a module is loaded: the texts arrive
// after that.
let texts: Record<string, string> | undefined;

/** The page's language, as chosen when it started. */
export let language = "en";

/** For dates and numbers: the way the browser asks for the page's language, so that both read as one. */
export let locale: string | undefined;

/** What stands between two sentences that are texts of their own. */
export let space = " ";

/** The key under which this browser keeps the person's own choice. */
export const LANGUAGE_KEY = "matura.language";

/** The text in the page's language, with each {name} replaced by its value. */
export function t(text: string, values?: Record<string, string | number>): string {
  const s = texts?.[text] ?? text;
  return values ? s.replace(/{(\w+)}/g, (place, name: string) => String(values[name] ?? place)) : s;
}

/**
 * Chooses among the languages the installation offers (none are named when there is only English; the first is the
 * default): the person's own choice, else the first the browser asks for, else the default. Then loads its texts;
 * when they cannot be had, the page is in English.
 */
export async function loadLanguage(offered: string[] | undefined, stored: string | null, wanted: readonly string[]): Promise<void> {
  if (!offered) {
    locale = wanted.find((w) => w.split("-")[0] === "en") ?? "en";
    return;
  }
  const short = (tag: string | null) => tag?.split("-")[0] ?? "";
  const found = [stored, ...wanted].map(short).find((l) => offered.includes(l)) ?? offered[0]!;
  if (found === "ja") {
    try {
      texts = (await import("./i18n/ja.json")).default;
    } catch {
      return;
    }
    space = "";
  }
  locale = wanted.find((w) => short(w) === found) ?? found;
  document.documentElement.lang = language = found;
}
