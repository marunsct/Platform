// SPDX-License-Identifier: Apache-2.0
import { expect, loaded, seed, signIn, test } from "../support/portal";

test("signing in through Keycloak returns to the address asked for, and signing out ends the session", async ({ fresh }) => {
  const { tenant, people } = seed();
  const page = await fresh();
  await page.goto(`/portal/t/${tenant.id}/members`);
  await signIn(page, people.owner.email);
  await loaded(page, "Members");
  await expect(page).toHaveURL(new RegExp(`/portal/t/${tenant.id}/members$`)); // no code or state left behind
  expect(await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))).not.toContain("eyJ");

  await page.reload(); // tokens live in memory: the identity provider's session signs in again without a form
  await loaded(page, "Members");

  await page.getByRole("button", { name: new RegExp(people.owner.email) }).click();
  await page.getByRole("menuitem", { name: "Sign out" }).click();
  await expect(page.locator("#kc-login")).toBeVisible();
  await page.goto("/portal/");
  await expect(page.locator("#kc-login")).toBeVisible();
});
