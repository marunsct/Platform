// SPDX-License-Identifier: Apache-2.0
// Support access: an operator asks, an owner answers, the operator looks (read-only) and ends it.
import { api } from "../support/api";
import { expect, loaded, seed, test, visit } from "../support/portal";
import { tokenOf } from "../support/people";

test("operator: asks for support access, sees the organisation read-only once approved, and ends it", async ({ as, problems }) => {
  problems.expectHttp(403, /\/v1\/tenants\//);
  const { tenant, people } = seed();
  const owner = api(await tokenOf(await as("owner")));
  const page = await as("operator");
  await visit(page, `/operator/tenants/${tenant.id}`, tenant.name);
  const section = page.getByRole("region", { name: "Support access" });
  await section.getByRole("button", { name: "Request support access" }).click();
  await page.getByLabel("Reason").fill("ticket 7: members missing");
  await page.getByLabel("For how long").selectOption("30");
  await page.getByRole("button", { name: "Send request" }).click();
  await expect(section.getByText("pending", { exact: true })).toBeVisible();
  await expect(section.getByRole("link", { name: "Open organisation" })).toHaveCount(0);

  const { items } = await owner("GET", `/v1/tenants/${tenant.id}/support-access`);
  const request = items.find((a: { state: string }) => a.state === "pending");
  await owner("POST", `/v1/tenants/${tenant.id}/support-access/${request.id}:approve`);
  await page.reload();
  await expect(section.getByText(/^active until /)).toBeVisible();

  await section.getByRole("link", { name: "Open organisation" }).click();
  await loaded(page, tenant.name);
  const note = page.getByRole("note");
  await expect(note).toContainText(/Support access until .*, read-only/);
  await page.getByRole("navigation", { name: "Main" }).getByRole("link", { name: "Members", exact: true }).click();
  await loaded(page, "Members");
  await expect(page.getByRole("row", { name: new RegExp(people.owner.email) })).toBeVisible();
  await expect(page.locator("main").getByRole("combobox")).toHaveCount(0);
  await expect(page.locator("main").getByRole("button")).toHaveText(["End now"]);

  await note.getByRole("button", { name: "End now" }).click();
  await expect(page.getByText("Support access needed")).toBeVisible();
  await expect(page.getByText(people.owner.email)).toHaveCount(0);
  await expect(note).toContainText("not a member");
});
