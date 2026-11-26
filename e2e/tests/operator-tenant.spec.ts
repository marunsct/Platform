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
    await operatorPage.getByRole("button", { name: "Suspend tenant" }).click();
    await expect(operatorPage.locator("main")).toContainText("unpaid invoice");
    await expect(operatorPage.getByRole("button", { name: "Resume" })).toBeVisible();

    const member = await as("member");
    await member.goto(`/portal/t/${tenant.id}`);
    await expect(member.getByText("Organisation suspended")).toBeVisible();
    await expect(member.locator("main")).not.toContainText("unpaid invoice"); // the reason is the operators'

    await operatorPage.getByRole("button", { name: "Resume" }).click();
    await operatorPage.getByRole("button", { name: "Resume tenant" }).click();
    await expect(operatorPage.getByRole("button", { name: "Suspend" })).toBeVisible();
    await expect(operatorPage.locator("main")).not.toContainText("unpaid invoice");
    await member.reload();
    await loaded(member, tenant.name);
  } finally {
    // whatever happened, the seeded organisation is left active for the other tests
    await operator("POST", `/admin/v1/tenants/${tenant.id}:resume`);
  }
});
