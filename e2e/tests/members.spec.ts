// SPDX-License-Identifier: Apache-2.0
// An owner manages a member: sessions (only for governed accounts), deactivation and reactivation.
import { api, keycloakAdmin } from "../support/api";
import { PSQL } from "../support/env";
import { expect, loaded, seed, signIn, test, visit } from "../support/portal";
import { tokenOf } from "../support/people";
import { execSync } from "node:child_process";

test("owner: sees a member's sessions, signs them out, deactivates and reactivates them", async ({ fresh, problems }) => {
  test.setTimeout(120_000);
  problems.expectHttp(403, /\/members\/[^/]+\/sessions$/); // not governed yet
  problems.expectHttp(422, /\/members\//); // the last owner
  const { run } = seed();
  const keycloak = await keycloakAdmin();
  const domain = `managed-${run}.test`;
  // people of this test's own: signing out and deactivating must not reach the seeded ones
  const person = async (who: string) => {
    const email = `${who}@${domain}`;
    await keycloak.createUser(email, who);
    const page = await fresh();
    await page.goto("/portal/account");
    await signIn(page, email);
    return { email, page, call: api(await tokenOf(page)) };
  };
  const owner = await person("owner");
  const member = await person("member");
  const tenant = await owner.call("POST", "/v1/tenants", { slug: `managed-${run}`, name: `Managed ${run}` });
  const invitation = await owner.call("POST", `/v1/tenants/${tenant.id}/invitations`, { email: member.email });
  await member.call("POST", "/v1/invitations:accept", { token: new URL(invitation.accept_url).searchParams.get("token") });
  const memberId = (await member.call("GET", "/v1/me")).user.id;

  const page = owner.page;
  await visit(page, `/t/${tenant.id}/members`, "Members");
  const row = page.getByRole("row", { name: new RegExp(member.email) });
  const dialog = page.getByRole("dialog").filter({ has: page.getByRole("heading", { name: /^Manage / }) });
  await row.getByRole("button", { name: "Manage" }).click();
  await expect(dialog).toContainText(/verified/i);
  await expect(dialog.getByRole("button", { name: "Sign out everywhere" })).toHaveCount(0);
  await dialog.getByRole("button", { name: "Done" }).click();

  // the organisation verifies the domain (marked in the database: there is no DNS here), and so governs the account
  await owner.call("POST", `/v1/tenants/${tenant.id}/domains`, { domain });
  execSync(`${PSQL} -c "UPDATE tenant_domain SET verified_at = now() WHERE domain = '${domain}'"`);
  await page.reload();
  await loaded(page, "Members");
  await row.getByRole("button", { name: "Manage" }).click();
  await expect(dialog.getByRole("region", { name: "Sessions" }).getByRole("listitem").first()).toContainText("Started");
  await dialog.getByRole("button", { name: "Sign out everywhere" }).click();
  await page.getByRole("dialog").filter({ hasText: "Every session of their account ends" }).getByRole("button", { name: "Sign them out" }).click();
  await expect(dialog).toContainText("Not signed in anywhere.");

  await dialog.getByRole("button", { name: "Deactivate" }).click();
  await page.getByRole("dialog").filter({ hasText: "They stay a member" }).getByRole("button", { name: "Deactivate" }).click();
  await expect(dialog).toContainText("Deactivated: no access to this organisation.");
  await expect(row).toContainText("deactivated");
  await expect(page.getByText(/ is deactivated$/)).toBeVisible(); // the row changes before the server answers
  expect((await owner.call("GET", `/v1/tenants/${tenant.id}/members`)).items.find((m: { user_id: string }) => m.user_id === memberId).status).toBe("deactivated");
  await dialog.getByRole("button", { name: "Reactivate" }).click();
  await expect(dialog).toContainText("Active in this organisation.");
  await expect(row).not.toContainText("deactivated");

  // the server keeps an active owner, whoever asks
  const ownerId = (await owner.call("GET", "/v1/me")).user.id;
  await expect(owner.call("PATCH", `/v1/tenants/${tenant.id}/members/${ownerId}`, { status: "deactivated" })).rejects.toThrow(/422 .*at least one active owner/);
});
