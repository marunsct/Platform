// SPDX-License-Identifier: Apache-2.0
// Where a text stops being JSON. Browsers word JSON.parse's failures differently and often leave the place out, so it
// is found here: the first character that no JSON could have there.

const token = /\s*(?:([{}[\]:,])|("(?:[^"\\\u0000-\u001f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*")|(-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?|true|false|null))/y;

/** The offset of the first thing that does not fit; the text's length when it ends too early, -1 when it is JSON. */
function failsAt(text: string): number {
  const open: string[] = [];
  // what may come next: a value, a member's name, the colon after it, or what follows a value
  let want: "value" | "first-value" | "name" | "first-name" | "colon" | "after" = "value";
  let at = 0;
  for (;;) {
    token.lastIndex = at;
    const m = token.exec(text);
    if (!m) {
      const rest = text.slice(at).search(/\S/);
      if (rest >= 0) return at + rest;
      return want === "after" && !open.length ? -1 : text.length;
    }
    const start = token.lastIndex - (m[1] ?? m[2] ?? m[3])!.length;
    const [, mark, string, word] = m;
    const value = want === "value" || want === "first-value";
    if (mark === "{" || mark === "[") {
      if (!value) return start;
      open.push(mark);
      want = mark === "{" ? "first-name" : "first-value";
    } else if (mark === "}" || mark === "]") {
      const fits = open.at(-1) === (mark === "}" ? "{" : "[") && (want === "after" || want === (mark === "}" ? "first-name" : "first-value"));
      if (!fits) return start;
      open.pop();
      want = "after";
    } else if (mark === ":") {
      if (want !== "colon") return start;
      want = "value";
    } else if (mark === ",") {
      if (want !== "after" || !open.length) return start;
      want = open.at(-1) === "{" ? "name" : "value";
    } else if (string !== undefined && (want === "name" || want === "first-name")) want = "colon";
    else if ((string !== undefined || word !== undefined) && value) want = "after";
    else return start;
    at = token.lastIndex;
  }
}

/** The line and column (from 1) where the text stops being JSON, or null. */
export function whereJsonFails(text: string): { line: number; column: number } | null {
  const at = failsAt(text);
  if (at < 0) return null;
  const before = text.slice(0, at).split("\n");
  return { line: before.length, column: before.at(-1)!.length + 1 };
}
