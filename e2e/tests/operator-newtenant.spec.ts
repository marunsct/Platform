// SPDX-License-Identifier: Apache-2.0
// An operator creates a tenant for a customer; its owner accepts from the email and has the organisation.
import { keycloakAdmin, linkIn, mailTo } from "../support/api";
import { MATURA } from "../support/env";
import { expect, loaded, seed, signIn, test, visit } from "../support/portal";

test("operator: creates a tenant, and its owner accepts from the email, signs in and sees it", async ({ as, fresh }) => {
  test.setTimeout(120_000);
  const { run } = seed();
  const email = `customer-${run}@portal.e2e.test`;
  const name = `Customer ${run}`;
  await (await keycloakAdmin()).createUser(email, "Cora");

  const operator = await as("operator");
  await visit(operator, "/operator/tenants", "Organisations");
  await operator.getByRole("button", { name: "New organisation" }).click();
  await operator.getByLabel("Name", { exact: true }).fill(name);
  await expect(operator.getByLabel("Address name")).toHaveValue(`customer-${run}`);
  await operator.getByLabel("Owner's email").fill(email);
  await operator.getByRole("button", { name: "Create organisation" }).click();
  await loaded(operator, name);
  // the link the new tenant came with, for an installation without mail or an operator who hands it over
  const first = await operator.getByLabel("Invitation link").inputValue();
  await operator.getByRole("button", { name: "Done" }).click();
  const waiting = operator.getByRole("region", { name: "Owner invitation" });
  await expect(waiting).toContainText(email);
  await expect(waiting).toContainText("pending");
  await waiting.getByRole("button", { name: "Resend" }).click();
  await expect(operator.getByLabel("Invitation link")).not.toHaveValue(first);
  const link = await operator.getByLabel("Invitation link").inputValue();
  await operator.getByRole("button", { name: "Done" }).click();
  // the resent email holds the link that works; the first one's no longer does
  await expect.poll(async () => linkIn(await mailTo(email, "invited you to"), `${MATURA}/invitations/accept`), { timeout: 30_000 }).toBe(link);

  const owner = await fresh();
  await owner.goto(link);
  await expect(owner.getByText(`Join ${name}`)).toBeVisible();
  await owner.locator("#signin").click();
  await signIn(owner, email);
  await expect(owner.getByText("You're in")).toBeVisible({ timeout: 20_000 });
  await owner.goto("/portal/");
  if (await owner.locator("#kc-login").isVisible().catch(() => false)) await signIn(owner, email);
  await loaded(owner, name);
  await expect(owner.getByText("you: owner")).toBeVisible();

  await operator.reload();
  await loaded(operator, name);
  await expect(operator.getByRole("region", { name: "Owner invitation" })).toHaveCount(0);
  await expect(operator.getByRole("row", { name: /^Members 1/ })).toBeVisible();
});
