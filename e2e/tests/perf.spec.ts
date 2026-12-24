// SPDX-License-Identifier: Apache-2.0
// Measures how fast the portal feels (docs/review/2026-11-29-portal-redesign.md §8.1): for Overview, Members, Audit
// log and the operator's Tenants, what a cold load transfers, which requests come before the page's first query, how
// much the layout shifts, and how long a click takes to paint. It records; it does not judge: the numbers go to
// test-results/portal-perf.json and are attached to the report. The stack is on this machine, so network time is
// nearly nothing: compare runs of the same machine only.
import { mkdirSync, writeFileSync } from "node:fs";
import type { Page } from "@playwright/test";
import { MATURA } from "../support/env";
import { expect, LOADING, loaded, seed, test, type Role } from "../support/portal";

const COLD_RUNS = 5;
const ROUND_TRIPS = 5;

interface Target {
  name: string;
  role: Role;
  path: (tid: string) => string;
  heading: (tenant: string) => string;
  /** The page's link in the navigation, and another page to go to and come back from. */
  link: string;
  other: { link: string; heading: (tenant: string) => string };
}

const overview = { link: "Overview", heading: (tenant: string) => tenant };
const TARGETS: Target[] = [
  { name: "Overview", role: "owner", path: (t) => `/t/${t}`, heading: overview.heading, link: "Overview", other: { link: "Members", heading: () => "Members" } },
  { name: "Members", role: "owner", path: (t) => `/t/${t}/members`, heading: () => "Members", link: "Members", other: overview },
  { name: "Audit log", role: "owner", path: (t) => `/t/${t}/audit`, heading: () => "Audit log", link: "Audit log", other: overview },
  { name: "Operator Tenants", role: "operator", path: () => "/operator/tenants", heading: () => "Organisations", link: "Organisations", other: { link: "Dashboard", heading: () => "Dashboard" } },
];

interface Request {
  method: string;
  url: string;
  type: string;
  /** Milliseconds after the first request was sent. */
  start: number;
  /** Bytes on the wire, headers included; 0 from the browser's cache. */
  bytes: number;
}

/** Records every request of a page, across the navigations of the sign-in. */
async function record(page: Page): Promise<Request[]> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Network.enable");
  const requests: Request[] = [];
  const open = new Map<string, Request>();
  let first: number | undefined;
  cdp.on("Network.requestWillBeSent", (e) => {
    first ??= e.timestamp;
    // a redirect keeps the request's id: what the redirect itself cost belongs to the request before
    const before = open.get(e.requestId);
    if (before && e.redirectResponse) before.bytes = e.redirectResponse.encodedDataLength;
    const r = { method: e.request.method, url: e.request.url, type: e.type ?? "Other", start: Math.round((e.timestamp - first) * 1000), bytes: 0 };
    open.set(e.requestId, r);
    requests.push(r);
  });
  cdp.on("Network.loadingFinished", (e) => {
    const r = open.get(e.requestId);
    if (r) r.bytes = e.encodedDataLength;
  });
  return requests;
}

/** Collects layout shifts and long tasks in every document the page opens. */
async function observe(page: Page) {
  await page.addInitScript(() => {
    const w = window as unknown as { __shift: number; __long: number[] };
    w.__shift = 0;
    w.__long = [];
    new PerformanceObserver((list) => {
      for (const e of list.getEntries() as (PerformanceEntry & { value: number; hadRecentInput: boolean })[]) if (!e.hadRecentInput) w.__shift += e.value;
    }).observe({ type: "layout-shift", buffered: true });
    new PerformanceObserver((list) => {
      for (const e of list.getEntries()) w.__long.push(Math.round(e.duration));
    }).observe({ type: "longtask", buffered: true });
  });
}

/**
 * Clicks a navigation link and measures, in the page, from the click to the first frame that shows the new heading with
 * nothing loading. skeleton says whether a loading state was seen on the way.
 */
async function clickToPaint(page: Page, link: string, heading: string, hover = 0) {
  const target = page.getByRole("navigation", { name: "Main" }).getByRole("link", { name: link, exact: true });
  if (hover) {
    await target.hover();
    await page.waitForTimeout(hover); // the pointer rests on the link: the time an intent prefetch has
  }
  await page.evaluate(
    ({ heading, loading }) => {
      const w = window as unknown as { __long: number[]; __paint: Promise<{ ms: number; skeleton: boolean }> };
      w.__long = [];
      w.__paint = new Promise((resolve) => {
        document.addEventListener(
          "click",
          (event) => {
            let skeleton = false;
            const look = () => {
              const busy = document.querySelector(loading);
              if (busy) skeleton = true;
              if (!busy && document.querySelector("main h1")?.textContent === heading)
                setTimeout(() => resolve({ ms: Math.round(performance.now() - event.timeStamp), skeleton })); // after this frame
              else requestAnimationFrame(look);
            };
            requestAnimationFrame(look);
          },
          { capture: true, once: true },
        );
      });
    },
    { heading, loading: LOADING },
  );
  await target.click();
  const paint = await page.evaluate(() => (window as unknown as { __paint: Promise<{ ms: number; skeleton: boolean }> }).__paint);
  await loaded(page, heading);
  const long = await page.evaluate(() => (window as unknown as { __long: number[] }).__long);
  return { ...paint, longestTask: Math.max(0, ...long) };
}

const median = (values: number[]) => [...values].sort((a, b) => a - b)[Math.floor(values.length / 2)]!;

/** An address without what differs between runs. */
function shape(url: string): string {
  const u = new URL(url);
  const path = u.pathname
    .replace(/[0-9a-f]{8}-[0-9a-f-]{27}/gi, "{id}")
    .replace(/(assets\/[\w.]+)-[\w-]{8}(\.\w+)$/, "$1$2");
  return `${u.origin === new URL(MATURA).origin ? "" : "(identity provider) "}${path}`;
}

test("perf: record load and navigation of the main pages", async ({ as, problems }, info) => {
  test.setTimeout(300_000);
  problems.expectHttp(404, /\/v1\/tenants\/[^/]+\/sso$/);
  const { tenant } = seed();
  const results: object[] = [];
  for (const target of TARGETS) {
    await test.step(target.name, async () => {
      const heading = target.heading(tenant.name);
      const cold = [];
      let page!: Page;
      for (let run = 0; run < COLD_RUNS; run++) {
        page = await as(target.role); // a context of its own: nothing cached, the sign-in session only
        await observe(page);
        const requests = await record(page);
        const started = Date.now();
        await page.goto(`/portal${target.path(tenant.id)}`);
        await expect(page.getByRole("heading", { level: 1, name: heading, exact: true })).toBeVisible({ timeout: 20_000 });
        await expect(page.locator(LOADING)).toHaveCount(0);
        const ready = Date.now() - started;
        await loaded(page, heading);
        const own = requests.filter((r) => r.url.startsWith(MATURA));
        const bytes = (type?: string) => own.filter((r) => !type || r.type === type).reduce((n, r) => n + r.bytes, 0);
        // the first request for data of the page itself: not who is signed in and their organisations, nor what the
        // shell asks for above every page (the support access banner)
        const query = requests.findIndex((r) => /\/(admin\/)?v1\/(?!me($|[/?]))/.test(r.url) && !/\/support-access($|\?)/.test(r.url));
        cold.push({
          readyMs: ready,
          cls: Number((await page.evaluate(() => (window as unknown as { __shift: number }).__shift)).toFixed(4)),
          transfer: { total: bytes(), script: bytes("Script"), stylesheet: bytes("Stylesheet"), font: bytes("Font") },
          beforeFirstQuery: query,
          firstQueryAtMs: requests[query]?.start,
          chain: requests.slice(0, query + 1).map((r) => `${r.method} ${shape(r.url)}`),
        });
      }
      // the last page is open and loaded: first to a page not visited yet, then back and forth between the two
      const other = target.other.heading(tenant.name);
      const first = await clickToPaint(page, target.other.link, other, 150);
      const back = [];
      for (let trip = 0; trip < ROUND_TRIPS; trip++) {
        back.push(await clickToPaint(page, target.link, heading));
        await clickToPaint(page, target.other.link, other);
      }
      const middle = cold[Math.floor(cold.length / 2)]!;
      results.push({
        page: target.name,
        cold: {
          runs: cold.length,
          readyMs: median(cold.map((c) => c.readyMs)),
          cls: Math.max(...cold.map((c) => c.cls)),
          firstQueryAtMs: median(cold.map((c) => c.firstQueryAtMs ?? 0)),
          transfer: middle.transfer,
          beforeFirstQuery: middle.beforeFirstQuery,
          chain: middle.chain,
        },
        firstVisit: { to: target.other.link, hoverMs: 150, ...first },
        secondVisit: {
          to: target.link,
          clickToPaintMs: median(back.map((b) => b.ms)),
          clickToPaintWorstMs: Math.max(...back.map((b) => b.ms)),
          skeleton: back.some((b) => b.skeleton),
          longestTaskMs: Math.max(...back.map((b) => b.longestTask)),
        },
      });
    });
  }
  const body = JSON.stringify({ measuredAt: new Date().toISOString(), results }, null, 2);
  const dir = new URL("../test-results/", import.meta.url);
  mkdirSync(dir, { recursive: true });
  writeFileSync(new URL("portal-perf.json", dir), body);
  await info.attach("portal-perf.json", { body, contentType: "application/json" });
});
