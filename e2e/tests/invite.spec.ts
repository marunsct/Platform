// SPDX-License-Identifier: Apache-2.0
import { linkIn, mailTo } from "../support/api";
import { KEYCLOAK, MATURA } from "../support/env";
import { clickBackdrop, expect, loaded, seed, signIn, test, visit } from "../support/portal";

test("owner invites a person, who creates an account from the email and joins", async ({ as, fresh, problems }) => {
  // Keycloak 26.8's registration page wires up a password field it leaves out while the email is still unverified
  problems.expectPageError(/reading 'addEventListener'[\s\S]*\/realms\/matura\/protocol\/openid-connect\/auth\?/);
  test.setTimeout(120_000);
  const { run, tenant } = seed();
  const email = `invitee-${run}@portal.e2e.test`;
  const password = "Invitee-correct-horse-42";
  const page = await as("owner");
  await visit(page, `/t/${tenant.id}/invitations`, "Invitations");

  await page.getByRole("button", { name: "Invite people" }).first().click();
  const dialog = page.getByRole("dialog").filter({ hasText: "Invite someone" });
  await dialog.getByLabel("Email").fill(email);
  await dialog.getByLabel("Role in AgentCanvas").selectOption("builder");
  await dialog.getByRole("button", { name: "Send invitation" }).click();
  const sent = page.getByRole("dialog").filter({ hasText: "Invitation sent" });
  const link = await sent.getByLabel("Invitation link").inputValue();
  expect(link.startsWith(`${MATURA}/invitations/accept?token=`)).toBe(true);
  await clickBackdrop(page); // the link is shown only now
  await expect(sent).toBeVisible();
  await sent.getByRole("button", { name: "Done" }).click();
  const row = page.getByRole("row", { name: new RegExp(email) });
  await expect(row).toContainText("pending");
  expect(linkIn(await mailTo(email, "You are invited to join an organisation"), `${MATURA}/invitations/accept`)).toBe(link);

  const invitee = await fresh();
  await invitee.goto(link);
  await expect(invitee.getByText(`Join ${tenant.name}`)).toBeVisible();
  expect(invitee.url()).not.toContain("token=");
  await invitee.locator("#signup").click();
  await invitee.locator("#email").fill(email);
  await invitee.locator("#firstName").fill("Ivy");
  await invitee.locator("#lastName").fill("Invitee");
  await invitee.locator("input[type=submit], button[type=submit]").click();
  await invitee.goto(linkIn(await mailTo(email, "erif"), `${KEYCLOAK}/`));
  await invitee.locator("#password-new").fill(password);
  await invitee.locator("#password-confirm").fill(password);
  await invitee.locator("input[type=submit], button[type=submit]").click();
  await expect(invitee.getByText("You're in")).toBeVisible({ timeout: 20_000 });

  await invitee.getByRole("link", { name: `Open ${tenant.name}` }).click(); // the same sign-in session: no form
  await loaded(invitee, tenant.name);
  await expect(invitee).toHaveURL(new RegExp(`/portal/t/${tenant.id}$`));
  await expect(invitee.getByText("you: member")).toBeVisible();

  await page.reload();
  await loaded(page, "Invitations");
  await expect(row).toContainText("accepted");
  await expect(row).toContainText("agentcanvas: builder");
});

test("owner revokes an invitation after confirming", async ({ as }) => {
  const { run, tenant } = seed();
  const email = `revoked-${run}@portal.e2e.test`;
  const page = await as("owner");
  await page.goto(`/portal/t/${tenant.id}/invitations?invite=true`);
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("Email").fill(email);
  await dialog.getByRole("button", { name: "Send invitation" }).click();
  await dialog.getByRole("button", { name: "Done" }).click();
  const row = page.getByRole("row", { name: new RegExp(email) });
  await row.getByRole("button", { name: "Revoke" }).click();
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(row).toContainText("pending");
  await row.getByRole("button", { name: "Revoke" }).click();
  await dialog.getByRole("button", { name: "Revoke" }).click();
  await expect(row).toContainText("revoked");
  await expect(row.getByRole("button")).toHaveCount(0);
});
