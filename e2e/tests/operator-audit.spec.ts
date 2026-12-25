// SPDX-License-Identifier: Apache-2.0
// The installation's audit log: what an operator did to a tenant appears there, and the chain verifies.
import { api } from "../support/api";
import { expect, seed, test, visit } from "../support/portal";
import { tokenOf } from "../support/people";

test("operator: sees their actions in the installation's log and verifies the chain", async ({ as }) => {
  const { run } = seed();
  const page = await as("operator");
  const call = api(await tokenOf(page));
  const slug = `audited-${run}`;
  const tenant = await call("POST", "/v1/tenants", { slug, name: `Audited ${run}`, owner_email: `${slug}@portal.e2e.test` });
  await call("POST", `/admin/v1/tenants/${tenant.id}:suspend`, { reason: `audit ${run}` });
  await call("POST", `/admin/v1/tenants/${tenant.id}:resume`);

  await visit(page, "/operator", "Dashboard");
  await page.getByRole("navigation", { name: "Main" }).getByRole("link", { name: "Audit log" }).click();
  await page.getByLabel("What").selectOption({ label: "Operators" });
  await expect(page.getByRole("row", { name: new RegExp(`created Audited ${run}`) })).toHaveCount(1);
  await visit(page, "/operator/audit?action=operator.tenant.", "Audit log"); // a link by the start of a code
  const rows = page.getByRole("row", { name: new RegExp(`Audited ${run}`) });
  await expect(rows).toHaveCount(3);
  await rows.nth(1).getByRole("button", { name: `(operator) changed the status of Audited ${run} to suspended.` }).click();
  await expect(rows.nth(1)).toContainText("operator.tenant.status.changed");
  await expect(page.locator("main pre")).toContainText(`audit ${run}`);
  await page.getByRole("button", { name: "Verify chain" }).click();
  await expect(page.getByText("Audit chain verified")).toBeVisible();
});
