// SPDX-License-Identifier: Apache-2.0
import { clickBackdrop, expect, seed, test, visit } from "../support/portal";

test("owner: create a SCIM token, use it and revoke it", async ({ as }) => {
  const { tenant } = seed();
  const page = await as("owner");
  await visit(page, `/t/${tenant.id}/scim`, "Directory sync");
  const base = (await page.locator("main code").first().innerText()).trim();

  await page.getByRole("button", { name: "New token" }).click();
  await page.getByRole("dialog").getByLabel("Name").fill("Okta e2e");
  await page.getByRole("dialog").getByRole("button", { name: "Create" }).click();
  const shown = page.getByRole("dialog").filter({ hasText: "Copy your token" });
  const token = await shown.getByLabel("SCIM token").inputValue();
  await clickBackdrop(page);
  await expect(shown).toBeVisible();
  await shown.getByRole("button", { name: "Done" }).click();
  await expect(page.locator("body")).not.toContainText(token);
  const users = () => fetch(`${base}/Users`, { headers: { Authorization: `Bearer ${token}` } }).then((r) => r.status);
  expect(await users()).toBe(200);

  const row = page.getByRole("row", { name: /Okta e2e/ });
  await row.getByRole("button", { name: "Revoke" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click();
  expect(await users(), "cancelling leaves the token alone").toBe(200);
  await row.getByRole("button", { name: "Revoke" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Revoke" }).click();
  await expect(row).toHaveCount(0);
  await expect(page.getByText("Token revoked")).toBeVisible(); // the row goes before the server answers
  expect(await users()).toBe(401);
});

test("admin: add a group mapping and remove it after confirming", async ({ as }) => {
  const { tenant } = seed();
  const page = await as("admin");
  await visit(page, `/t/${tenant.id}/scim`, "Directory sync");
  await page.getByRole("button", { name: "New mapping" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("Group name").fill("Builders");
  await dialog.getByRole("combobox", { name: "App" }).click();
  await dialog.getByRole("option", { name: "agentcanvas" }).click();
  await dialog.getByRole("combobox", { name: "Role" }).click();
  await dialog.getByRole("option", { name: "builder" }).click();
  await dialog.getByRole("button", { name: "Add" }).click();
  const row = page.getByRole("row", { name: /Builders/ });
  await expect(row).toContainText("builder");

  await row.getByRole("button", { name: "Remove" }).click();
  await expect(dialog).toContainText("Remove this mapping?");
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(row).toHaveCount(1);
  await row.getByRole("button", { name: "Remove" }).click();
  await dialog.getByRole("button", { name: "Remove mapping" }).click();
  await expect(row).toHaveCount(0);
});
