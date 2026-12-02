// SPDX-License-Identifier: Apache-2.0
// An operator finds a user, deactivates them (they are refused everywhere), reactivates and deletes them.
import { api, keycloakAdmin } from "../support/api";
import { MATURA } from "../support/env";
import { expect, loaded, seed, signIn, test, visit } from "../support/portal";
import { holder, tokenOf } from "../support/people";

test("operator: deactivates a user, who is refused, and deletes another", async ({ as, browser, fresh, problems }) => {
  test.setTimeout(120_000);
  problems.expectHttp(409, /\/admin\/v1\/users\//); // the only owner
  const { run } = seed();
  const email = `leaver-${run}@portal.e2e.test`;
  await (await keycloakAdmin()).createUser(email, "Leaver");
  const person = await fresh();
  await person.goto("/portal/account");
  await signIn(person, email);
  const token = await tokenOf(person);
  const name = `Solo ${run}`;
  const tenant = await api(token)("POST", "/v1/tenants", { slug: `solo-${run}`, name });
  const status = () => fetch(`${MATURA}/v1/tenants/${tenant.id}`, { headers: { Authorization: `Bearer ${token}` } }).then((r) => r.status);
  expect(await status()).toBe(200);

  const page = await as("operator");
  await visit(page, "/operator/users", "Users");
  await page.getByLabel("Search users").fill(email);
  await page.getByRole("link", { name: "Leaver E2E" }).click();
  await loaded(page, "Leaver E2E");
  await expect(page.getByRole("region", { name: "Organisations" })).toContainText(name);

  await page.getByRole("button", { name: "Deactivate", exact: true }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Deactivate them" }).click();
  await expect(page.getByText("deactivated", { exact: true })).toBeVisible();
  // the token they held stops at once
  await expect.poll(status).toBe(401);
  await page.getByRole("button", { name: "Reactivate" }).click();
  await expect(page.getByText("active", { exact: true }).first()).toBeVisible();
  await expect(page.getByRole("button", { name: "Deactivate", exact: true })).toBeVisible();

  await page.getByRole("button", { name: "Delete", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("Type their email address to confirm").fill(email);
  await dialog.getByRole("button", { name: "Delete user" }).click();
  await expect(dialog.getByRole("alert")).toContainText(name);

  await dialog.getByRole("button", { name: "Cancel" }).click();

  // someone who owns nothing is erased
  const other = `gone-${run}@portal.e2e.test`;
  const id = await holder(browser, other);
  await visit(page, `/operator/users/${id}`, "Holder E2E");
  await page.getByRole("button", { name: "Delete", exact: true }).click();
  await dialog.getByLabel("Type their email address to confirm").fill(other);
  await dialog.getByRole("button", { name: "Delete user" }).click();
  await loaded(page, "deleted user");
  await expect(page.locator("main")).not.toContainText(other);
  await expect(page.locator("main").getByRole("button")).toHaveCount(0);
});
