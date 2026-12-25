// SPDX-License-Identifier: Apache-2.0
// Holds the catalogue to the sources, read as text: what is written in English on a translated page has a text in every
// language, and nothing is left over.
import { parseAst } from "vite";
import { describe, expect, it } from "vitest";
import { OPERATOR_NAV, TENANT_NAV, trail } from "../app/nav";
import { TENANT_STATUSES, statusLabel } from "../operator/status";
import ja from "./ja.json";

/** The portal's sources by their path in src. */
const sources = Object.entries(import.meta.glob<string>("../**/*.{ts,tsx}", { query: "?raw", import: "default", eager: true }))
  .map(([path, text]) => ({ name: path.replace("../", ""), text }))
  .filter((s) => !/\.test\.|^i18n|testing/.test(s.name));

/** The frame, the kit it is made of, and the pages of a member. A page joins the list when its texts are wrapped. */
const TRANSLATED = [
  "main.tsx",
  ...["errors.ts", "slug.ts"].map((f) => `lib/${f}`),
  ...["AssistantGate", "CommandPalette", "CreateTenant", "Launcher", "NotMember", "OrganisationSwitcher", "PendingDeletion", "Rail", "SecondFactor", "Shell"].map((f) => `app/${f}.tsx`),
  ...["SignInMethods", "startup", "states", "TopBar", "UserFrame", "UserShell", "WaitingApprovals"].map((f) => `app/${f}.tsx`),
  "operator/status.tsx",
  ...["Account", "Home", "Join", "NotFound", "Organisations", "OrgPortal", "Overview", "account/ApiKeys", "account/Approvals", "account/Clients"].map((f) => `pages/${f}.tsx`),
  ...sources.map((s) => s.name).filter((f) => /^ui\/.*x$/.test(f)),
];

/** What t() may be given other than a text written there: each stands for a closed list, never for someone's data. */
const WORDS: Record<string, string[]> = {
  "item.label": [...TENANT_NAV, ...OPERATOR_NAV].flatMap((g) => g.items.map((i) => i.label)),
  "g.label": [...TENANT_NAV, ...OPERATOR_NAV].flatMap((g) => (g.label ? [g.label] : [])),
  "p.label": [],
  "i.label": [],
  // the names of all pages, those outside the navigation too
  name: ["/organisations", "/account", "/join", "/o/$slug", "/o/$slug/account"].map((id) => trail(id, {})[0]!.label),
  role: ["owner", "admin", "billing", "member", "operator"],
  "org.tenant_role": [],
  "statusLabel(status)": TENANT_STATUSES.map(statusLabel),
  "statusLabel(org.status)": [],
  "user.status": ["active", "deactivated", "deleted"],
};

/** What stays as it is in every language. */
const SAME = new Set(["Powered by {product}"]);
const NOT_WORDS = /^([a-z-]+|Esc|⌘ K|Ctrl K|:|\?|—|…)$/;

type Node = { type: string; start: number; end: number; [k: string]: unknown };

/** The texts written as a constant beside what uses them (`const COPY_FAILED = "…"`). */
const constants = new Map(sources.flatMap((s) => [...s.text.matchAll(/^(?:export )?const ([A-Z][A-Z_]+) = "([^"\n]+)";$/gm)].map((m) => [m[1]!, m[2]!] as const)));

function walk(n: unknown, visit: (n: Node, inFunction: boolean) => boolean | void, inFunction = false): void {
  if (Array.isArray(n)) return n.forEach((x) => walk(x, visit, inFunction));
  if (!n || typeof n !== "object" || typeof (n as Node).type !== "string") return;
  const node = n as Node;
  if (visit(node, inFunction) === false) return;
  const inside = inFunction || /Function/.test(node.type);
  for (const [k, v] of Object.entries(node)) if (k !== "type" && typeof v === "object") walk(v, visit, inside);
}

const used = new Set<string>(Object.values(WORDS).flat());
const problems: string[] = [];
const bare: string[] = [];
for (const s of sources) {
  const calls = /import \{[^}]*\bt\b[^}]*\} from "[./]+i18n"/.test(s.text);
  if (!calls && !TRANSLATED.includes(s.name)) continue;
  const at = (n: Node) => `${s.name}:${s.text.slice(0, n.start).split("\n").length} ${s.text.slice(n.start, n.end).slice(0, 90)}`;
  walk(parseAst(s.text, { lang: "tsx" }), (n, inFunction) => {
    if (calls && n.type === "CallExpression" && (n.callee as Node & { name?: string }).name === "t") {
      if (!inFunction) problems.push(`called while the module loads: ${at(n)}`);
      const take = (a: Node): void => {
        const code = s.text.slice(a.start, a.end);
        if (a.type === "Literal" && typeof a.value === "string") used.add(a.value);
        else if (a.type === "ConditionalExpression") [a.consequent, a.alternate].forEach((x) => take(x as Node));
        else if (constants.has(code)) used.add(constants.get(code)!);
        else if (!(code in WORDS)) problems.push(`not a text written here: ${at(n)}`);
      };
      take((n.arguments as Node[])[0]!);
    }
    if (!TRANSLATED.includes(s.name)) return;
    const said = n.type === "JSXText" ? (n.value as string).trim() : n.type === "JSXAttribute" && /^(aria-label|name|title|label|placeholder|description|hint|confirmLabel|submitLabel|alt)$/.test((n.name as { name?: string }).name ?? "") ? (n.value as { value?: unknown } | null)?.value : "";
    if (typeof said === "string" && /[A-Za-z]/.test(said) && !NOT_WORDS.test(said)) bare.push(at(n));
  });
}

const places = (text: string) => [...new Set([...text.matchAll(/{\w+}/g)].map((m) => m[0]))].sort();

describe("the texts in the sources", () => {
  it("are written in t(), as they are and while rendering", () => {
    expect(problems).toEqual([]);
  });
  it("leave no words outside t() on a translated page", () => {
    expect(bare).toEqual([]);
  });
});

describe("the Japanese catalogue", () => {
  const texts: Record<string, string> = ja;
  it("has every text", () => {
    expect([...used].filter((k) => !(k in texts)).sort()).toEqual([]);
  });
  it("has no text that nothing shows", () => {
    expect(Object.keys(texts).filter((k) => !used.has(k))).toEqual([]);
  });
  it("is sorted, so that two people's additions meet in one place", () => {
    expect(Object.keys(texts)).toEqual(Object.keys(texts).sort());
  });
  it("keeps the places of every text", () => {
    // {what} is an English phrase from the page that asks ("manage agents"): the Japanese sentence does without it
    const own = (k: string) => places(k).filter((p) => p !== "{what}");
    expect(Object.entries(texts).filter(([k, v]) => own(k).join() !== places(v).join())).toEqual([]);
  });
  it("says each in Japanese", () => {
    expect(Object.entries(texts).filter(([k, v]) => !v.trim() || (!/[\u3040-\u30ff\u4e00-\u9fff]/.test(v) && !SAME.has(k)))).toEqual([]);
  });
  it("is written one way: no half-width kana, no space beside Japanese punctuation, sentences end with 。", () => {
    const wrong = Object.entries(texts).filter(([k, v]) => /[\uff61-\uff9f]|[。、] | [。、]|[,.!?]$/.test(v) || (/ .*[a-z)}]\.$/.test(k) && k !== "Acme Inc." && !/。$/.test(v)));
    expect(wrong).toEqual([]);
  });
});
