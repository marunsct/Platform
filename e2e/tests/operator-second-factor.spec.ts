// SPDX-License-Identifier: Apache-2.0
// An operator whose sign-in had no second factor: ordinary pages work, and the operator area leads them to give one
// (technical specification §4).
import { keycloakAdmin } from "../support/api";
import { enrolSecondFactor, expect, loaded, seed, signIn, test, visit } from "../support/portal";

test("a person made operator while signed in steps up from the portal", async ({ fresh }) => {
  const kc = await keycloakAdmin();
  const email = `stepup-${seed().run}-${Date.now().toString(36).slice(-5)}@portal.e2e.test`;
  await kc.createUser(email, "Stepup");
  const page = await fresh();
  await page.goto("/portal/account");
  await signIn(page, email);
  await loaded(page, "My account");
  await kc.grantOperator(email);

  await visit(page, "/account", "My account"); // signed in again by the session, still without a factor
  await page.getByRole("navigation", { name: "Main" }).getByRole("button", { name: /Choose organisation/ }).click();
  await page.getByRole("dialog", { name: "Switch organisation" }).getByRole("button", { name: "Installation" }).click();
  await expect(page.getByText("Second factor needed").last()).toBeVisible();
  await page.getByRole("button", { name: "Continue with your second factor" }).click();
  await enrolSecondFactor(page);
  await loaded(page, "Dashboard");
  await expect(page).toHaveURL(/\/portal\/operator\/?$/);
  await expect(page.getByRole("region", { name: "Organisations" })).toContainText("active");
});
