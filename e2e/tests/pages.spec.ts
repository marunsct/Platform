// SPDX-License-Identifier: Apache-2.0
// Every page, for every role, loads without a console error or a refused request.
import { expect, loaded, seed, test, visit, type Role } from "../support/portal";

const pages = [
  { path: "", nav: "Overview", heading: null, admin: false },
  { path: "/members", nav: "Members", heading: "Members", admin: false },
  { path: "/invitations", nav: "Invitations", heading: "Invitations", admin: true },
  { path: "/apps", nav: "App access", heading: "App access", admin: false },
  { path: "/workspaces", nav: "Workspaces", heading: "Workspaces", admin: false },
  { path: "/roles", nav: "Roles", heading: "Roles", admin: false },
  { path: "/collections", nav: "Role collections", heading: "Role collections", admin: true },
  { path: "/agents", nav: "Agents", heading: "Agents", admin: true },
  { path: "/sso", nav: "Single sign-on", heading: "Single sign-on", admin: true },
  { path: "/scim", nav: "Directory sync", heading: "Directory sync", admin: true },
  { path: "/audit", nav: "Audit log", heading: "Audit log", admin: true },
  { path: "/settings", nav: "Settings", heading: "Settings", admin: true },
] as const;

/** A tenant that has no identity provider answers 404, which the page shows as "Not connected". */
const noConnection = /\/v1\/tenants\/[^/]+\/sso$/;

for (const role of ["owner", "admin", "member"] as Role[]) {
  const manages = role !== "member";

  test(`${role}: every page loads from its address`, async ({ as, problems }) => {
    problems.expectHttp(404, noConnection);
    const { tenant } = seed();
    const page = await as(role);
    for (const p of pages) {
      await test.step(p.nav, async () => {
        await visit(page, `/t/${tenant.id}${p.path}`, p.heading ?? tenant.name);
        const refused = page.getByText("You need admin access");
        await expect(refused).toHaveCount(p.admin && !manages ? 1 : 0);
        await expect(page.getByText("Couldn't load this")).toHaveCount(0);
      });
    }
    await visit(page, "/account", "My account");
    await expect(page.getByRole("row", { name: new RegExp(tenant.name) })).toContainText(role);
    // members land on the organisation's portal, owners and admins on its home
    await page.goto("/portal/");
    await loaded(page, manages ? tenant.name : "Your apps");
    await page.goto("/portal/no/such/page");
    await expect(page.getByText(/not found/i).first()).toBeVisible();
  });

  test(`${role}: the sidebar offers the pages the role may open`, async ({ as, problems }) => {
    problems.expectHttp(404, noConnection);
    const { tenant } = seed();
    const page = await as(role);
    await visit(page, `/t/${tenant.id}`, tenant.name);
    const nav = page.getByRole("navigation", { name: "Main" });
    for (const p of pages) {
      const link = nav.getByRole("link", { name: p.nav, exact: true });
      if (p.admin && !manages) {
        await expect(link).toHaveCount(0);
        continue;
      }
      await link.click();
      await loaded(page, p.heading ?? tenant.name);
    }
    await nav.getByRole("link", { name: "My account" }).click();
    await loaded(page, "My account");
  });
}

test("member: no control that can only be refused", async ({ as }) => {
  const { tenant, people } = seed();
  const page = await as("member");
  await visit(page, `/t/${tenant.id}`, tenant.name);
  await expect(page.getByRole("button", { name: "Rename" })).toHaveCount(0);
  await expect(page.getByText("Pending invitations")).toHaveCount(0);
  await visit(page, `/t/${tenant.id}/members`, "Members");
  await expect(page.getByRole("button", { name: "Invite people" })).toHaveCount(0);
  await expect(page.getByRole("combobox")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Remove" })).toHaveCount(0);
  await expect(page.getByRole("row", { name: new RegExp(people.member.email) }).getByRole("button", { name: "Leave" })).toBeVisible();
  for (const [path, heading] of [["/apps", "App access"], ["/workspaces", "Workspaces"], ["/roles", "Roles"]] as const) {
    await visit(page, `/t/${tenant.id}${path}`, heading);
    await expect(page.locator("main").getByRole("button", { name: /^(Add|New|Create|Grant|Enable|Disable|Remove|Delete|Revoke|Edit|Archive|Rename)/ })).toHaveCount(0);
  }
});

test("admin: owner-only controls are not offered", async ({ as, problems }) => {
  problems.expectHttp(404, noConnection);
  const { tenant, people } = seed();
  const page = await as("admin");
  await visit(page, `/t/${tenant.id}/scim`, "Directory sync");
  await expect(page.getByText("Only owners can manage SCIM tokens.")).toBeVisible();
  await expect(page.getByRole("button", { name: "New token" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "New mapping" })).toBeVisible();
  await visit(page, `/t/${tenant.id}/members`, "Members");
  const owner = page.getByRole("row", { name: new RegExp(people.owner.email) });
  await expect(owner.getByRole("combobox")).toHaveCount(0);
  await expect(owner.getByRole("button")).toHaveCount(0);
  await expect(page.getByRole("row", { name: new RegExp(people.member.email) }).getByRole("option", { name: "owner" })).toBeDisabled();
});

test("operator who is not a member: pages explain the refusal instead of loading for ever", async ({ as, problems }) => {
  problems.expectHttp(403, /\/v1\/tenants\//);
  problems.expectHttp(404, noConnection);
  const { tenant } = seed();
  const page = await as("operator");
  for (const p of pages) {
    await test.step(p.nav, async () => {
      await visit(page, `/t/${tenant.id}${p.path}`, p.heading ?? tenant.name);
      await expect(page.getByRole("note")).toContainText("installation operator");
    });
  }
});

test("audit events open from the keyboard", async ({ as }) => {
  const { tenant } = seed();
  const page = await as("owner");
  await visit(page, `/t/${tenant.id}/audit`, "Audit log");
  const toggle = page.getByTitle("Show or hide the event's details").first();
  await toggle.focus();
  await page.keyboard.press("Enter");
  await expect(toggle).toHaveAttribute("aria-expanded", "true");
  await expect(page.locator("pre")).toContainText('"hash"');
  await page.keyboard.press("Enter");
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  await page.getByRole("button", { name: "Verify chain" }).click();
  await expect(page.getByText("Audit chain verified")).toBeVisible();
});

test("my account links to Keycloak's account console, which opens", async ({ as }) => {
  const page = await as("member");
  await visit(page, "/account", "My account");
  await page.getByRole("link", { name: "Edit profile and security" }).click();
  await expect(page.getByRole("heading", { name: /personal info/i })).toBeVisible({ timeout: 20_000 });
});
