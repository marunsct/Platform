// SPDX-License-Identifier: Apache-2.0
// Plans and a tenant's plan: a limit below what is used is accepted, and the next person to join is told in plain words.
import { api, keycloakAdmin } from "../support/api";
import { expect, seed, signIn, test, visit } from "../support/portal";
import { tokenOf } from "../support/people";

test("operator: a member limit below usage is saved, and the next acceptance says the plan is full", async ({ as, fresh, problems }) => {
  test.setTimeout(120_000);
  problems.expectHttp(402, /\/v1\/invitations:accept/);
  const { run } = seed();
  const plan = `small-${run}`;
  const email = `late-${run}@portal.e2e.test`;
  const keycloak = await keycloakAdmin();
  await keycloak.createUser(email, "Late");
  // an owner of this tenant's own, so that no other test's person gains an organisation
  await keycloak.createUser(`boss-${email}`, "Boss");
  const boss = await fresh();
  await boss.goto("/portal/account");
  await signIn(boss, `boss-${email}`);
  const owner = api(await tokenOf(boss));
  const page = await as("operator");
  const operator = api(await tokenOf(page));
  const tenant = await owner("POST", "/v1/tenants", { slug: `full-${run}`, name: `Full ${run}` });
  const invitation = await owner("POST", `/v1/tenants/${tenant.id}/invitations`, { email });
  await operator("PUT", `/admin/v1/plans/${plan}`, { name: `Small ${run}`, limits: { max_members: 5, features: { sso: true } } });

  await visit(page, `/operator/tenants/${tenant.id}`, tenant.name);
  await page.getByRole("button", { name: "Change plan" }).click();
  await page.getByLabel("Plan", { exact: true }).selectOption(plan);
  await page.getByRole("button", { name: "Save" }).click();
  await expect(page.getByRole("row", { name: /^Members 1 5/ })).toBeVisible();

  await visit(page, "/operator/plans", "Plans");
  await page.getByRole("button", { name: `Edit Small ${run}` }).click();
  await page.getByLabel("Max members").fill("0"); // below the one member it has
  await page.getByRole("button", { name: "Save" }).click();
  await expect(page.getByRole("dialog")).toBeHidden(); // closed once saved; the plan's name may itself hold a "0"
  const stored = (await operator("GET", "/admin/v1/plans")).items.find((p: { id: string }) => p.id === plan);
  expect(stored.limits).toEqual({ max_members: 0, features: { sso: true } }); // what the page does not show is kept

  await visit(page, `/operator/tenants/${tenant.id}`, tenant.name);
  await expect(page.getByRole("row", { name: /^Members 1/ })).toContainText("at the limit");
  const invitee = await fresh();
  await invitee.goto(invitation.accept_url);
  await invitee.locator("#signin").click();
  await signIn(invitee, email);
  await expect(invitee.getByText(`You cannot join ${tenant.name} yet`)).toBeVisible({ timeout: 20_000 });
  await expect(invitee.getByText("The plan allows 0 members and the organisation has 1")).toBeVisible();
});
