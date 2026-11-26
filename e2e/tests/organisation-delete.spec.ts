// SPDX-License-Identifier: Apache-2.0
// An owner deletes their organisation from Settings; a member is told until when it can be restored; the owner restores.
import { api, keycloakAdmin } from "../support/api";
import { expect, loaded, seed, signIn, test, visit } from "../support/portal";
import { tokenOf } from "../support/people";

test("owner: deletes an organisation, its member sees the purge date, and the owner restores it", async ({ fresh, problems }) => {
  test.setTimeout(120_000);
  problems.expectHttp(403, /\/v1\/tenants\//); // pages open while it changes under them
  problems.expectHttp(404, /\/sso$/); // Settings: no identity provider is connected
  const { run } = seed();
  const name = `Leaving ${run}`;
  // people of this test's own, so that no other test's person gains an organisation
  const keycloak = await keycloakAdmin();
  const person = async (who: string) => {
    const email = `${who}-leaving-${run}@portal.e2e.test`;
    await keycloak.createUser(email, who);
    const page = await fresh();
    await page.goto("/portal/account");
    await signIn(page, email);
    return { email, page, call: api(await tokenOf(page)) };
  };
  const owner = await person("owner");
  const member = await person("member");
  const tenant = await owner.call("POST", "/v1/tenants", { slug: `leaving-${run}`, name });
  const invitation = await owner.call("POST", `/v1/tenants/${tenant.id}/invitations`, { email: member.email });
  await member.call("POST", "/v1/invitations:accept", { token: new URL(invitation.accept_url).searchParams.get("token") });

  await visit(owner.page, `/t/${tenant.id}/settings`, "Settings");
  await expect(owner.page.getByRole("region", { name: "Plan and usage" })).toContainText("Members");
  await owner.page.getByRole("button", { name: "Delete organisation" }).click();
  await owner.page.getByLabel("Type the organisation's name to confirm").fill(name);
  await owner.page.getByRole("button", { name: `Delete ${name}` }).click();
  await expect(owner.page.locator("main").getByText(`${name} is pending deletion`)).toBeVisible();

  await member.page.goto(`/portal/t/${tenant.id}/members`);
  await expect(member.page.getByText(`${name} is pending deletion`)).toBeVisible();
  await expect(member.page.locator("main")).toContainText(String(new Date(Date.now() + 30 * 86_400_000).getFullYear()));
  await expect(member.page.getByRole("button", { name: "Restore organisation" })).toHaveCount(0);

  await owner.page.getByRole("button", { name: "Restore organisation" }).click();
  await loaded(owner.page, "Settings");
  await member.page.reload();
  await loaded(member.page, "Members");
});
