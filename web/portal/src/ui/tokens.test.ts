// SPDX-License-Identifier: Apache-2.0
// The contrast of the design tokens, read from styles.css: text 4.5:1, outlines of controls and focus indicators 3:1
// (WCAG 2.1 AA), in both themes. A value that fails is changed in lightness only.
import { describe, expect, it } from "vitest";

// the tests run in Node, whose types the portal does not otherwise need; a CSS import would come back empty here
const { readFileSync } = (await import("node:fs" as string)) as { readFileSync: (path: URL, encoding: "utf8") => string };
const css = readFileSync(new URL("../styles.css", import.meta.url), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");

type Theme = "light" | "dark";
type Rgb = [number, number, number];

const COLOUR = /oklch\(\s*([\d.]+)\s+([\d.]+)\s+([\d.]+)\s*\)/;
const PAIR = new RegExp(`light-dark\\(\\s*(${COLOUR.source})\\s*,\\s*(${COLOUR.source})\\s*\\)`);

/** A colour of the stylesheet in one theme: light-dark(oklch(…), oklch(…)), or one oklch(…) for both. */
function parse(value: string, theme: Theme): Rgb {
  const pair = PAIR.exec(value);
  const colour = pair ? (theme === "light" ? pair[1]! : pair[5]!) : value;
  const m = COLOUR.exec(colour);
  if (!m) throw new Error(`not an opaque oklch colour: ${value}`);
  return linearRgb(Number(m[1]), Number(m[2]), Number(m[3]));
}

/** OKLCH to linear sRGB (Ottosson's matrices), clipped to the sRGB gamut as a screen would show it. */
function linearRgb(L: number, C: number, h: number): Rgb {
  const a = C * Math.cos((h * Math.PI) / 180);
  const b = C * Math.sin((h * Math.PI) / 180);
  const l = (L + 0.3963377774 * a + 0.2158037573 * b) ** 3;
  const m = (L - 0.1055613458 * a - 0.0638541728 * b) ** 3;
  const s = (L - 0.0894841775 * a - 1.291485548 * b) ** 3;
  const clip = (x: number) => Math.min(1, Math.max(0, x));
  return [
    clip(4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s),
    clip(-1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s),
    clip(-0.0041960863 * l - 0.7034186147 * m + 1.707614701 * s),
  ];
}

function contrast(x: Rgb, y: Rgb): number {
  const luminance = ([r, g, b]: Rgb) => 0.2126 * r + 0.7152 * g + 0.0722 * b;
  const [hi, lo] = [luminance(x), luminance(y)].sort((p, q) => q - p) as [number, number];
  return (hi + 0.05) / (lo + 0.05);
}

const root = /^:root\s*\{([\s\S]*?)^\}/m.exec(css)![1]!;
const tokens = new Map([...root.matchAll(/--([\w-]+):\s*([^;]+);/g)].map((m) => [m[1]!, m[2]!.trim()]));
function token(name: string, theme: Theme): Rgb {
  const value = tokens.get(name);
  if (!value) throw new Error(`no token --${name}`);
  return parse(value, theme);
}

const CANVASES = ["bg", "bg-elevated", "bg-subtle"];
const RAILS = ["rail-bg", "rail-bg-installation", "rail-hover", "rail-active"];
const on = (texts: string[], grounds: string[]) => texts.flatMap((t) => grounds.map((g) => [t, g] as const));

const TEXT = [
  ...on(["fg", "fg-muted", "fg-subtle", "accent", "accent-text", "danger", "success", "warning"], CANVASES),
  ...on(["fg", "fg-muted"], ["bg-muted"]),
  ...["accent", "danger", "success", "warning"].flatMap((tone) => on(["fg", tone === "accent" ? "accent-text" : tone], [`${tone}-subtle`])),
  ...on(["accent-fg"], ["accent", "accent-hover"]),
  ...on(["danger-fg"], ["danger", "danger-hover"]),
  ...on(["rail-fg", "rail-fg-muted"], RAILS),
];

/** What marks a control or the focus: the outline of inputs, the focus outline on the canvas and on the rail. */
const OUTLINES = [...on(["border-strong", "accent"], CANVASES), ...on(["rail-focus"], RAILS)];

describe.each(["light", "dark"] as const)("contrast, %s", (theme) => {
  it.each(TEXT)("text --%s on --%s is at least 4.5:1", (text, ground) => {
    expect(contrast(token(text, theme), token(ground, theme))).toBeGreaterThanOrEqual(4.5);
  });

  it.each(OUTLINES)("outline --%s on --%s is at least 3:1", (line, ground) => {
    expect(contrast(token(line, theme), token(ground, theme))).toBeGreaterThanOrEqual(3);
  });

  it.each([0, 1, 2, 3, 4, 5, 6, 7])("identity colour %i carries its text at 4.5:1", (i) => {
    const text = /\.identity-7\s*\{\s*color:\s*([^;]+);/.exec(css)![1]!;
    const ground = new RegExp(`\\.identity-${i}\\s*\\{\\s*background:\\s*([^;]+);`).exec(css)![1]!;
    expect(contrast(parse(text, theme), parse(ground, theme))).toBeGreaterThanOrEqual(4.5);
  });
});

describe("the stylesheet", () => {
  it("writes each colour once, for both themes", () => {
    expect(css).not.toContain("prefers-color-scheme");
    // the person's choice of theme changes the colour scheme and nothing else
    for (const theme of ["light", "dark"]) {
      const block = new RegExp(`:root\\[data-theme="${theme}"\\]\\s*\\{([^}]*)\\}`).exec(css)![1]!;
      expect(block.trim()).toBe(`color-scheme: ${theme};`);
    }
    const colours = [...css.matchAll(/(--[\w-]+):\s*(?:light-dark|oklch)\(/g)].map((m) => m[1]!);
    expect(colours.filter((name, i) => colours.indexOf(name) !== i)).toEqual([]);
  });

  it("calculates contrast as WCAG does", () => {
    expect(contrast(linearRgb(1, 0, 0), linearRgb(0, 0, 0))).toBeCloseTo(21, 1);
  });
});
