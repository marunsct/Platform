// SPDX-License-Identifier: Apache-2.0
// The operator's tenants table: search, status filter and paging over more tenants than one page holds.
import { api } from "../support/api";
import { expect, loaded, seed, test, visit } from "../support/portal";
import { holder, tokenOf } from "../support/people";

test("operator: finds a tenant by address name, filters by status and loads the next page", async ({ as, browser }) => {
  test.setTimeout(120_000);
  const { run } = seed();
  const operator = api(await tokenOf(await as("operator")));
  // a person of their own, so that no seeded person's organisations change
  const owner = await holder(browser, `bulk-${run}-${Date.now().toString(36)}@portal.e2e.test`);
  const stamp = Date.now().toString(36).slice(-5);
  const slug = (n: number) => `bulk-${stamp}-${String(n).padStart(3, "0")}`;
  for (let n = 0; n < 110; n++) {
    const t = await operator("POST", "/v1/tenants", { slug: slug(n), name: `Bulk ${stamp} ${n}`, owner_id: owner });
    if (n < 2) await operator("POST", `/admin/v1/tenants/${t.id}:suspend`, { reason: "e2e" });
  }

  const page = await as("operator");
  await visit(page, "/operator/tenants", "Organisations");
  const rows = page.locator("main tbody tr");
  await expect(rows).toHaveCount(100);
  await page.getByRole("button", { name: "Load more" }).click();
  await expect.poll(() => rows.count()).toBeGreaterThan(110);

  await page.getByLabel("Search organisations").fill(slug(42));
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toContainText(slug(42));

  await page.getByLabel("Search organisations").fill(`bulk-${stamp}`);
  await page.getByLabel("Status").selectOption("suspended");
  await expect(rows).toHaveCount(2);
  for (const row of await rows.all()) await expect(row).toContainText("suspended");

  await rows.first().getByRole("link").click();
  await loaded(page, `Bulk ${stamp} 0`);
});
