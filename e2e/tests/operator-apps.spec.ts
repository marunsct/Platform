// SPDX-License-Identifier: Apache-2.0
// An app's roles are edited in the operator area; a tenant's Roles page only shows them.
import { expect, seed, test, visit } from "../support/portal";

test("operator: creates, edits and deletes an app's role without opening a tenant", async ({ as, problems }) => {
  const { run, tenant } = seed();
  problems.expectHttp(403, /\/v1\/tenants\/[^/]+\/apps$/); // which apps the organisation enabled is its own business
  const role = `e2e-${run}`;
  const page = await as("operator");
  await visit(page, "/operator/apps", "Apps");
  await page.getByRole("link", { name: "AgentCanvas" }).click();
  await page.getByRole("button", { name: "New role" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("Name").fill(role);
  await dialog.getByRole("button", { name: "Create role" }).click();
  await expect(page.getByText(`Role ${role} created`)).toBeVisible();
  const card = page.locator("main div.p-4").filter({ hasText: role });
  await card.getByRole("button", { name: "Edit" }).click();
  await dialog.getByLabel("Description").fill("made by a browser test");
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(card).toContainText("made by a browser test");

  // an organisation's Roles page shows the role, with nothing to change it
  await visit(page, `/t/${tenant.id}/roles`, "Roles");
  await expect(page.locator("main")).toContainText(role);
  await expect(page.locator("main").getByRole("button", { name: /^(New role|Edit|Delete)$/ })).toHaveCount(0);

  await page.getByRole("link", { name: "Edit roles under Installation" }).click();
  await page.getByRole("link", { name: "AgentCanvas" }).click();
  await card.getByRole("button", { name: "Delete" }).click();
  await dialog.getByRole("button", { name: "Delete" }).click();
  await expect(card).toHaveCount(0);
});
