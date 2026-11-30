// SPDX-License-Identifier: Apache-2.0
// The portal's own typefaces arrive from maturad itself, and the test fixture notices what the
// Content-Security-Policy refuses.
import { MATURA } from "../support/env";
import { expect, Problems, seed, stateFile, test, visit } from "../support/portal";

test("the portal renders in its own typefaces, with nothing fetched from elsewhere", async ({ as }) => {
  const { tenant } = seed();
  const page = await as("owner");
  const elsewhere: string[] = [];
  page.on("request", (r) => {
    if (["font", "stylesheet", "image"].includes(r.resourceType()) && !r.url().startsWith(MATURA) && !r.url().startsWith("data:")) elsewhere.push(r.url());
  });
  await visit(page, `/t/${tenant.id}/apps`, "App access"); // its apps' slugs are set in the monospace
  for (const family of ["Instrument Sans Variable", "Geist Mono Variable"]) {
    const loaded = await page.evaluate(async (family) => {
      await document.fonts.ready;
      const faces = [...document.fonts].filter((f) => f.family.replace(/"/g, "") === family);
      return { used: faces.filter((f) => f.status === "loaded").length, check: document.fonts.check(`14px '${family}'`) };
    }, family);
    expect(loaded.used, `loaded faces of ${family}`).toBeGreaterThan(0);
    expect(loaded.check).toBe(true);
  }
  await expect(page.locator("body")).toHaveCSS("font-family", /^"Instrument Sans Variable"/);
  expect(elsewhere).toEqual([]);
});

test("guardrail: a Content-Security-Policy violation is reported with its directive", async ({ browser }) => {
  // a Problems of its own: the one this test causes must not fail it
  const context = await browser.newContext({ baseURL: MATURA, storageState: stateFile("owner") });
  const problems = new Problems();
  await problems.watch(context);
  const page = await context.newPage();
  await visit(page, "/account", "My account");
  expect(problems.unexpected()).toEqual([]);
  await page.evaluate(() => document.querySelector("main")!.setAttribute("style", "color: red")); // style-src 'self'
  await expect.poll(() => problems.unexpected().join("\n")).toMatch(/Content-Security-Policy violation of "style-src-attr"/);
  await context.close();
});
