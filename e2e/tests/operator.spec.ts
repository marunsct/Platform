// SPDX-License-Identifier: Apache-2.0
// The operator area (/portal/operator): only operators have it.
import { expect, loaded, seed, test, visit } from "../support/portal";

test("operator: Installation in the switcher, with the installation's counts", async ({ as }) => {
  const { tenant } = seed();
  const page = await as("operator");
  await visit(page, "/account", "My account");
  const nav = page.getByRole("navigation", { name: "Main" });
  await nav.getByRole("button", { name: /Choose organisation/ }).click();
  const menu = page.getByRole("menu");
  // an operator's switcher lists their own organisations only; others are reached from the operator area
  await expect(menu.getByRole("menuitem", { name: new RegExp(tenant.name) })).toHaveCount(0);
  await menu.getByRole("menuitem", { name: "Installation" }).click();
  await loaded(page, "Dashboard");
  await expect(page).toHaveURL(/\/portal\/operator\/?$/);
  await expect(page.getByRole("region", { name: "Organisations" })).toContainText("active");
  await expect(page.getByRole("region", { name: "Users" })).toContainText("active");
  await expect(page.getByRole("row", { name: /agentcanvas/ })).toBeVisible();
  await expect(nav.getByRole("link", { name: "Members" })).toHaveCount(0);
});

test("owner: no Installation, and the operator area is not found", async ({ as }) => {
  const { tenant } = seed();
  const page = await as("owner");
  await visit(page, `/t/${tenant.id}`, tenant.name);
  await page.getByRole("navigation", { name: "Main" }).getByRole("button", { name: new RegExp(tenant.name) }).click();
  await expect(page.getByRole("menuitem", { name: "Installation" })).toHaveCount(0);
  await page.goto("/portal/operator");
  await expect(page.getByText("Page not found")).toBeVisible();
});
