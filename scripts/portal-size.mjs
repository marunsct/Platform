#!/usr/bin/env node
// SPDX-License-Identifier: Apache-2.0
// The portal's size budget (docs/review/2026-11-29-portal-redesign.md §8.1). Prints the raw and gzip size of every
// built file and exits 1 when a budget is exceeded.
//
//   node scripts/portal-size.mjs [--dir <build directory>] [--report-only] [--json]
//
//   --dir          the build to measure, default internal/portal/dist (what maturad embeds)
//   --report-only  print the same, but exit 0 when over budget
//   --json         print one JSON object instead of the table
//
// kB is 1000 bytes, as Vite reports it. gzip is level 9, which is what a server that compresses once at start-up uses.
import { readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";
import { gzipSync } from "node:zlib";

const BUDGET = {
  // gzip. Raised from 135 kB on 2026-11-30 (integration of the portals, collections and assistant round): the entry
  // was already 140.4 kB at fd7196a and this round left it at 140.2 kB. 109 kB of it is the vendor half (React,
  // TanStack Router and Query, the shell's icons), which only $initial modules reach (vite.config.ts); lowering it
  // further means taking the router or the query client out of the first load, which is not a cheap change. 142 kB
  // leaves 1.8 kB of room, so that growth is still caught; the redesign's 135 kB stays the target.
  // 143 kB since 2026-12-25 (Japanese, web/portal/src/i18n): the t() around the texts of the frame and of its first
  // pages, and i18n.ts, brought the entry from 141.9 to 142.4 kB. The Japanese texts are a chunk of their own.
  entryScript: 143_000,
  routeChunk: 30_000, // gzip, the largest one
  assistantPanel: 25_000, // gzip, the assistant's own chunk (docs/review/2026-11-30-assistant-ux.md §7)
  stylesheet: 12_000, // gzip
  fonts: 110_000, // all woff2 files
  preloadedFonts: 55_000,
  coldLoad: 215_000, // script and style compressed, preloaded fonts as they are
};

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const { values } = parseArgs({
  options: { dir: { type: "string" }, "report-only": { type: "boolean", default: false }, json: { type: "boolean", default: false } },
});
const dir = values.dir ? resolve(values.dir) : join(root, "internal/portal/dist");

function walk(at) {
  return readdirSync(at, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(join(at, e.name)) : [join(at, e.name)]));
}

let index;
try {
  index = readFileSync(join(dir, "index.html"), "utf8");
} catch {
  console.error(`portal-size: no build in ${dir} (index.html is missing)`);
  process.exit(2);
}

const files = walk(dir)
  .map((path) => {
    const name = relative(dir, path).split("\\").join("/");
    const compressible = /\.(js|css|html|svg|json|txt)$/.test(name);
    const raw = statSync(path).size;
    return { name, raw, gzip: compressible ? gzipSync(readFileSync(path), { level: 9 }).length : raw };
  })
  .sort((a, b) => a.name.localeCompare(b.name));

/** The built files index.html asks for in tags that match: their names relative to the build directory. */
function referenced(tag, attribute, test = () => true) {
  return [...index.matchAll(new RegExp(`<${tag}\\b[^>]*>`, "g"))]
    .map((m) => m[0])
    .filter(test)
    .map((t) => new RegExp(`\\b${attribute}="([^"]+)"`).exec(t)?.[1])
    .filter(Boolean)
    .map((url) => url.replace(/^\/portal\//, "").replace(/^\.?\//, ""));
}

const rel = (value) => (t) => new RegExp(`\\brel="${value}"`).test(t);
const entry = new Set([...referenced("script", "src"), ...referenced("link", "href", rel("modulepreload"))]);
const styles = new Set(referenced("link", "href", rel("stylesheet")));
const preloaded = new Set(referenced("link", "href", (t) => rel("preload")(t) && /\bas="font"/.test(t)));

const sum = (list, key) => list.reduce((n, f) => n + f[key], 0);
const scripts = files.filter((f) => f.name.endsWith(".js"));
const entryFiles = scripts.filter((f) => entry.has(f.name));
const chunks = scripts.filter((f) => !entry.has(f.name));
const css = files.filter((f) => f.name.endsWith(".css"));
const fonts = files.filter((f) => f.name.endsWith(".woff2"));
const preloadedFonts = fonts.filter((f) => preloaded.has(f.name));
if (!entryFiles.length) {
  console.error(`portal-size: index.html in ${dir} names no built script`);
  process.exit(2);
}

// the chunk Vite names after src/assistant/Panel.tsx: without it the budget would pass by measuring nothing
const panel = chunks.filter((f) => /(^|\/)Panel-[\w-]+\.js$/.test(f.name));
if (!panel.length) {
  console.error(`portal-size: ${dir} has no chunk of the assistant's panel (assets/Panel-*.js)`);
  process.exit(2);
}

const cold = [...entryFiles, ...css.filter((f) => styles.has(f.name))];
const measures = [
  { id: "entryScript", label: "Entry script, gzip", value: sum(entryFiles, "gzip") },
  { id: "routeChunk", label: "Largest route chunk, gzip", value: Math.max(0, ...chunks.map((f) => f.gzip)) },
  { id: "assistantPanel", label: "Assistant panel chunk, gzip", value: sum(panel, "gzip") },
  // the stylesheets index.html asks for, or the largest of those a route brings, whichever is more
  { id: "stylesheet", label: "Stylesheet, gzip", value: Math.max(sum(css.filter((f) => styles.has(f.name)), "gzip"), ...css.map((f) => f.gzip), 0) },
  { id: "fonts", label: "Fonts (all woff2 files)", value: sum(fonts, "raw") },
  { id: "preloadedFonts", label: "Fonts, preloaded", value: sum(preloadedFonts, "raw") },
  { id: "coldLoad", label: "Cold load, compressed (script, style, preloaded font)", value: sum(cold, "gzip") + sum(preloadedFonts, "raw") },
].map((m) => ({ ...m, budget: BUDGET[m.id], over: m.value > BUDGET[m.id] }));
// what travels while the server does not compress
const coldRaw = sum(cold, "raw") + sum(preloadedFonts, "raw");
const over = measures.filter((m) => m.over);

const kb = (n) => (n / 1000).toFixed(1).padStart(8) + " kB";
if (values.json) {
  console.log(JSON.stringify({ dir, files, measures, coldLoadUncompressed: coldRaw }, null, 2));
} else {
  const width = Math.max(...files.map((f) => f.name.length), 4);
  console.log(`${"File".padEnd(width)}  ${"raw".padStart(11)}  ${"gzip".padStart(11)}`);
  for (const f of files) console.log(`${f.name.padEnd(width)}  ${kb(f.raw)}  ${kb(f.gzip)}`);
  console.log("");
  const label = Math.max(...measures.map((m) => m.label.length));
  for (const m of measures) console.log(`${m.over ? "OVER" : "ok  "}  ${m.label.padEnd(label)}  ${kb(m.value)}  (budget ${kb(m.budget).trim()})`);
  console.log(`      ${"Cold load as served uncompressed".padEnd(label)}  ${kb(coldRaw)}`);
}
if (over.length) {
  const said = `portal-size: over budget: ${over.map((m) => m.label).join("; ")}`;
  console.error(values["report-only"] ? `${said} (report only: not failing)` : said);
  if (!values["report-only"]) process.exit(1);
}
