// SPDX-License-Identifier: Apache-2.0
// A tenant's record in the operator area: usage and limits, suspend with a reason and resume.
import { api } from "../support/api";
import { expect, loaded, seed, test, visit } from "../support/portal";
import { tokenOf } from "../support/people";

test("operator: suspends a tenant with a reason, its member is told, and resuming restores it", async ({ as, problems }) => {
  const { tenant } = seed();
  problems.expectHttp(403, /\/v1\/tenants\//);
  const operatorPage = await as("operator");
  const operator = api(await tokenOf(operatorPage));
  try {
    await visit(operatorPage, `/operator/tenants/${tenant.id}`, tenant.name);
    await expect(operatorPage.getByRole("row", { name: /^Members \d+/ })).toBeVisible(); // other tests add people to it
    await expect(operatorPage.getByRole("region", { name: "Data placements" })).toContainText("agentcanvas");
    await operatorPage.getByRole("button", { name: "Suspend" }).click();
    await operatorPage.getByLabel("Reason").fill("unpaid invoice");
    await operatorPage.getByRole("button", { name: "Suspend organisation" }).click();
    await expect(operatorPage.locator("main")).toContainText("unpaid invoice");
    await expect(operatorPage.getByRole("button", { name: "Resume" })).toBeVisible();
    await expect(operatorPage.getByText("Organisation suspended")).toBeVisible(); // the page changes before the server answers

    const member = await as("member");
    await member.goto(`/portal/t/${tenant.id}`);
    await expect(member.getByText("Organisation suspended")).toBeVisible();
    await expect(member.locator("main")).not.toContainText("unpaid invoice"); // the reason is the operators'

    await operatorPage.getByRole("button", { name: "Resume" }).click();
    await operatorPage.getByRole("button", { name: "Resume organisation" }).click();
    await expect(operatorPage.getByRole("button", { name: "Suspend" })).toBeVisible();
    await expect(operatorPage.locator("main")).not.toContainText("unpaid invoice");
    await expect(operatorPage.getByText("Organisation resumed")).toBeVisible();
    await member.reload();
    await loaded(member, tenant.name);
  } finally {
    // whatever happened, the seeded organisation is left active for the other tests
    await operator("POST", `/admin/v1/tenants/${tenant.id}:resume`);
  }
});

test("operator: deletes a tenant with grace days and its typed address name, and restores it", async ({ as }) => {
  const { run } = seed();
  const slug = `doomed-${run}`;
  const operatorPage = await as("operator");
  const operator = api(await tokenOf(operatorPage));
  const tenant = await operator("POST", "/v1/tenants", { slug, name: `Doomed ${run}`, owner_email: `doomed-${run}@portal.e2e.test` }); // no member
  await operator("POST", `/admin/v1/tenants/${tenant.id}:suspend`, { reason: "unpaid invoice" });
  try {
    await visit(operatorPage, `/operator/tenants/${tenant.id}`, tenant.name);
    await operatorPage.getByRole("button", { name: "Delete" }).click();
    const confirm = operatorPage.getByRole("button", { name: "Delete organisation" });
    await expect(confirm).toBeDisabled();
    await operatorPage.getByLabel("Days until the purge").fill("14");
    await operatorPage.getByLabel("Reason (optional)").fill("customer left");
    await operatorPage.getByLabel(`Type ${slug} to confirm`).fill(slug);
    await confirm.click();
    const main = operatorPage.locator("main");
    await expect(main).toContainText("pending deletion");
    await expect(main).toContainText("Purge date");
    await expect(main).toContainText("customer left");
    await operatorPage.getByRole("button", { name: "Restore" }).click();
    await operatorPage.getByRole("button", { name: "Restore organisation" }).click();
    await expect(operatorPage.getByRole("button", { name: "Resume" })).toBeVisible(); // suspended, as before
    await expect(main).toContainText("unpaid invoice");
    await expect(main).not.toContainText("Purge date");
  } finally {
    // leave nothing for the other tests to see: purged at the next round
    await operator("DELETE", `/admin/v1/tenants/${tenant.id}?grace_days=0`);
  }
});
