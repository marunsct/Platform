// SPDX-License-Identifier: Apache-2.0
// Self sign-up (access features §4): an owner makes a sign-up link; a new person registers through it, confirms the
// address by the mail in Mailpit and lands, signed in, in the organisation, as a member who cannot make organisations
// of their own; the link used up or ended is closed.
import { api, linkIn, mailTo } from "../support/api";
import { KEYCLOAK, MATURA } from "../support/env";
import { tokenOf } from "../support/people";
import { expect, loaded, seed, test, visit } from "../support/portal";
import type { Page } from "@playwright/test";

const password = "Joiner-correct-horse-42";

/** Registers on Keycloak's page from the join page, confirms the address by mail and sets the password. */
async function registerThrough(page: Page, email: string, name: string) {
  await page.getByRole("button", { name: "Create an account" }).click();
  await page.locator("#email").fill(email);
  await page.locator("#firstName").fill(name);
  await page.locator("#lastName").fill("Joiner");
  await page.locator("input[type=submit], button[type=submit]").click();
  await page.goto(linkIn(await mailTo(email, "erif"), `${KEYCLOAK}/`));
  await page.locator("#password-new").fill(password);
  await page.locator("#password-confirm").fill(password);
  await page.locator("input[type=submit], button[type=submit]").click();
}

test("an owner's sign-up link lets a new person join as a member, until it is used up or ended", async ({ as, fresh, problems }) => {
  // Keycloak 26.8's registration page wires up a password field it leaves out while the email is still unverified
  problems.expectPageError(/reading 'addEventListener'[\s\S]*\/realms\/matura\/protocol\/openid-connect\/auth\?/);
  problems.expectHttp(410, /\/signup\/preview\?code=/); // the closed link, at the end
  test.setTimeout(180_000);
  const { run, tenant, people } = seed();
  const owner = await as("owner");
  await visit(owner, `/t/${tenant.id}/invitations`, "Invitations");
  const section = owner.getByRole("region", { name: "Self sign-up" });
  await expect(section).toContainText("Off.");

  // a member cannot make one
  const member = await as("member");
  const memberApi = api(await tokenOf(member));
  await expect(memberApi("POST", `/v1/tenants/${tenant.id}/signup-links`, { label: "no" })).rejects.toThrow(/403/);

  await section.getByRole("button", { name: "Turn on" }).click();
  const dialog = owner.getByRole("dialog").filter({ hasText: "New sign-up link" });
  await dialog.getByLabel("Label").fill(`Demo ${run}`);
  await dialog.getByLabel("How many people").fill("2");
  await dialog.getByRole("button", { name: "Make link" }).click();
  const made = owner.getByRole("dialog").filter({ hasText: "Sign-up link made" });
  const link = await made.getByLabel("Sign-up link").inputValue();
  expect(link.startsWith(`${MATURA}/portal/join?code=`)).toBe(true);
  await made.getByRole("button", { name: "Done" }).click();
  await expect(section).toContainText("On: 1 link");

  // a new person: the join page names the organisation, Keycloak registers them, the mail confirms the address
  const email = `joiner-${run}@portal.e2e.test`;
  const joiner = await fresh();
  await joiner.goto(link);
  await expect(joiner.getByRole("heading", { level: 1, name: `Join ${tenant.name}` })).toBeVisible();
  expect(joiner.url()).not.toContain("code="); // taken out of the address bar, kept for the trip to Keycloak
  await registerThrough(joiner, email, "Jo");
  // back from Keycloak, signed in: joined, and inside the organisation without another step
  await expect(joiner).toHaveURL(new RegExp(`/portal/t/${tenant.id}$`), { timeout: 30_000 });
  await loaded(joiner, tenant.name);
  await expect(joiner.getByText("you: member")).toBeVisible();

  // a person who joined by a link makes no organisation of their own (asked in a second tab of the same session)
  const home = await joiner.context().newPage();
  const joinerApi = api(await tokenOf(home));
  await expect(joinerApi("POST", "/v1/tenants", { slug: `mine-${run}`, name: "Mine" })).rejects.toThrow(/403/);
  const me = await joinerApi<{ can_create_tenant: boolean }>("GET", "/v1/me");
  expect(me.can_create_tenant).toBe(false);
  await home.goto(`${MATURA}/portal/`);
  await home.waitForLoadState("networkidle");
  await expect(home.getByRole("button", { name: "Create an organisation" })).toHaveCount(0);

  // the owner sees them as a member who joined by the link, which counted one use
  await visit(owner, `/t/${tenant.id}/members`, "Members");
  const row = owner.getByRole("row", { name: new RegExp(email) });
  await expect(row).toContainText("member");
  await expect(row).toContainText(`joined by sign-up link (Demo ${run})`);
  await visit(owner, `/t/${tenant.id}/invitations`, "Invitations");
  await expect(section.getByRole("row", { name: new RegExp(`Demo ${run}`) })).toContainText("1 / 2");

  // ended: closed, to everyone, at once; the person who joined stays
  await section.getByRole("row", { name: new RegExp(`Demo ${run}`) }).getByRole("button", { name: "End link" }).click();
  await owner.getByRole("dialog").getByRole("button", { name: "End link" }).click();
  await expect(section).toContainText("Off.");
  const late = await fresh();
  await late.goto(link);
  await expect(late.getByText("This sign-up link is no longer open")).toBeVisible();
  await expect(late.getByRole("button", { name: "Create an account" })).toHaveCount(0);
  await visit(owner, `/t/${tenant.id}/members`, "Members");
  await expect(owner.getByRole("row", { name: new RegExp(email) })).toBeVisible();
  expect(people.member.email).not.toBe(email);
});
