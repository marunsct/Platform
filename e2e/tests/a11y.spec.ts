// SPDX-License-Identifier: Apache-2.0
// Every route of the portal, for an owner, a member and an operator, in light and dark, on a desktop and on a phone:
// no axe violation and no horizontal scroll of the document.
//
// What is wrong today is listed in EXPECTED, with the finding (§3) or section of
// docs/review/2026-11-29-portal-redesign.md it belongs to. A finding axe cannot see (most of A1–A9 and M1–M8: names,
// keyboard models, control sizes) is not listed: the vitest files of the components and pages hold those. The list is exact: a violation that is not in it fails the test, and so does an entry that no longer
// happens. Whoever fixes a page removes its entries. Each run writes what it found to test-results/a11y-<role>.json.
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import AxeBuilder from "@axe-core/playwright";
import type { Page } from "@playwright/test";
import { animationsDone, expect, LOADING, seed, test, type Role } from "../support/portal";
import { callerAs } from "../support/people";

type Theme = "light" | "dark";
type Viewport = "desktop" | "phone";
const VIEWPORTS: Record<Viewport, { width: number; height: number }> = { desktop: { width: 1280, height: 800 }, phone: { width: 390, height: 844 } };
const THEMES: Theme[] = ["light", "dark"];
const ROLES = ["owner", "member", "operator"] as const satisfies readonly Role[];

/** Every route of web/portal/src/app/router.tsx; the first test below fails when one is missing. */
const ROUTES = [
  "/",
  "/organisations",
  "/account",
  // without a sign-up code: the page that says the link is no longer open, shown before the router and its shell
  "/join",
  "/t/$tid",
  "/t/$tid/members",
  "/t/$tid/invitations",
  "/t/$tid/apps",
  "/t/$tid/workspaces",
  "/t/$tid/roles",
  "/t/$tid/collections",
  "/t/$tid/collections/$id",
  "/t/$tid/agents",
  "/t/$tid/audit",
  "/t/$tid/scim",
  "/t/$tid/sso",
  "/t/$tid/settings",
  // the organisation's own page of apps, for its members: its address name in place of $slug
  "/o/$slug",
  "/o/$slug/account",
  "/operator",
  "/operator/tenants",
  "/operator/tenants/$tenantId",
  "/operator/users",
  "/operator/users/$userId",
  "/operator/apps",
  "/operator/apps/$slug",
  "/operator/plans",
  "/operator/services",
  "/operator/assistant",
  "/operator/deletions",
  "/operator/audit",
  "/operator/tokens",
] as const;
type Route = (typeof ROUTES)[number];

interface Expected {
  /** The finding of the review it belongs to (U5, M4, …), or the section that plans its fix. */
  finding: string;
  /** The axe rule, or "horizontal-scroll". */
  rule: string;
  routes: readonly Route[];
  /** Left out: every role, both viewports, both themes. */
  roles?: readonly (typeof ROLES)[number][];
  viewports?: readonly Viewport[];
  themes?: readonly Theme[];
}

const EXPECTED: Expected[] = [];

/** The full paths router.tsx declares. */
function declaredRoutes(): string[] {
  const source = readFileSync(new URL("../../web/portal/src/app/router.tsx", import.meta.url), "utf8");
  const found = new Map<string, { parent: string; path: string }>();
  for (const m of source.matchAll(/const (\w+) = createRoute\(\{\s*getParentRoute: \(\) => (\w+),\s*path: "([^"]*)"/g))
    found.set(m[1]!, { parent: m[2]!, path: m[3]! });
  const full = (name: string): string => {
    const r = found.get(name);
    return r ? `${full(r.parent)}/${r.path}`.replace(/\/+/g, "/").replace(/(.)\/$/, "$1") : "";
  };
  return [...new Set([...found.keys()].map(full))];
}

test("a11y: the list of routes is the router's", () => {
  expect(declaredRoutes().sort()).toEqual([...ROUTES].sort());
});

/** Waits for the page at an address, whatever it says: some words of it, a quiet network and nothing loading. */
async function settled(page: Page, path: string) {
  await page.goto(`/portal${path}`);
  // the shell's main, or the words of a page that is shown without the shell
  await expect(page.locator("main, #root h1, #root p").first()).toBeVisible({ timeout: 20_000 });
  await page.waitForLoadState("networkidle");
  await expect(page.locator(LOADING)).toHaveCount(0);
}

/** The address of the first record a list links to. */
async function firstRecord(page: Page, list: string): Promise<string> {
  await settled(page, list);
  const link = page.locator(`main a[href^="/portal${list}/"]`).first();
  await expect(link).toBeVisible();
  return (await link.getAttribute("href"))!.split("/").pop()!.split("?")[0]!;
}

async function violations(page: Page): Promise<{ rule: string; where: string }[]> {
  // two frames, so that what a change of theme or width starts has started; then until it has ended
  await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
  await animationsDone(page);
  const axe = await new AxeBuilder({ page }).analyze();
  const found = axe.violations.map((v) => ({
    rule: v.id,
    where: `${v.help}: ${v.nodes.slice(0, 4).map((n) => n.target.join(" ")).join(", ")}`,
  }));
  const wider = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  if (wider > 0) found.push({ rule: "horizontal-scroll", where: `the document is ${wider}px wider than the window` });
  return found;
}

for (const role of ROLES) {
  test(`a11y: ${role}, every route in both themes at both widths`, async ({ as, browser, problems }) => {
    test.setTimeout(600_000);
    // an organisation without an identity provider, and an operator who is not a member of the organisation
    problems.expectHttp(404, /\/v1\/tenants\/[^/]+\/sso$/);
    if (role === "operator") problems.expectHttp(403, /\/v1\/tenants\//);
    // the operator is not a member: the organisation's portal says so, as for any name
    if (role === "operator") problems.expectHttp(404, /\/v1\/portal\//);
    const { tenant } = seed();
    const page = await as(role);
    await page.setViewportSize(VIEWPORTS.desktop);

    // a person who is not an operator gets Not found whatever the record, so any id will do
    const ids = {
      $tid: tenant.id,
      $tenantId: tenant.id,
      $userId: role === "operator" ? await firstRecord(page, "/operator/users") : "00000000-0000-0000-0000-000000000000",
      $slug: "agentcanvas",
      // a collection of the organisation's, for its owner; anyone else gets Not found whatever the id
      $id: role === "owner" ? (await (await callerAs(browser, "owner"))<{ id: string }>("POST", `/v1/tenants/${tenant.id}/role-collections`, { name: `A11y ${Date.now().toString(36)}` })).id : "00000000-0000-0000-0000-000000000000",
    };

    const report: { route: Route; viewport: Viewport; theme: Theme; rule: string; where: string }[] = [];
    const wrong: string[] = [];
    for (const route of ROUTES) {
      await test.step(route, async () => {
        const path = route.startsWith("/o/") ? route.replace("$slug", tenant.slug) : route.replace(/\$\w+/g, (name) => ids[name as keyof typeof ids]);
        await page.setViewportSize(VIEWPORTS.desktop);
        await page.emulateMedia({ colorScheme: "light" });
        await settled(page, path);
        for (const viewport of Object.keys(VIEWPORTS) as Viewport[]) {
          await page.setViewportSize(VIEWPORTS[viewport]);
          for (const theme of THEMES) {
            await page.emulateMedia({ colorScheme: theme });
            const found = await violations(page);
            report.push(...found.map((f) => ({ route, viewport, theme, ...f })));
            const expected = EXPECTED.filter(
              (e) => e.routes.includes(route) && (e.roles?.includes(role) ?? true) && (e.viewports?.includes(viewport) ?? true) && (e.themes?.includes(theme) ?? true),
            );
            const at = `${route} (${viewport}, ${theme})`;
            for (const f of found) if (!expected.some((e) => e.rule === f.rule)) wrong.push(`${at}: ${f.rule}: ${f.where}`);
            for (const e of expected)
              if (!found.some((f) => f.rule === e.rule)) wrong.push(`${at}: the expected failure ${e.finding} (${e.rule}) passes now: remove it from EXPECTED`);
          }
        }
      });
    }
    const results = new URL("../test-results/", import.meta.url);
    mkdirSync(results, { recursive: true });
    writeFileSync(new URL(`a11y-${role}.json`, results), JSON.stringify(report, null, 2));
    expect(wrong, "axe violations and horizontal scroll that differ from EXPECTED").toEqual([]);
  });
}
