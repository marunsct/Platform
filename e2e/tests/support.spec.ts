// SPDX-License-Identifier: Apache-2.0
// Support access: an operator asks, an owner answers, the operator looks (read-only) and ends it.
import { api, linkIn, mailTo } from "../support/api";
import { MATURA } from "../support/env";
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
  await expect(note).not.toContainText("Support access until");
});

test("the whole loop: the owner is emailed, answers in the portal and revokes; an admin only looks; off refuses", async ({ as, problems }) => {
  test.setTimeout(120_000);
  problems.expectHttp(403, /\/support-access$/); // the refused request
  problems.expectHttp(403, /\/v1\/tenants\//); // the operator's pages once the access is revoked
  problems.expectHttp(404, /\/sso$/); // Settings: no identity provider may be connected
  const { tenant, people } = seed();
  const settings = `/portal/t/${tenant.id}/settings`;
  const reason = `ticket ${Date.now().toString(36)}: sign-in fails`;
  const operator = await as("operator");
  await visit(operator, `/operator/tenants/${tenant.id}`, tenant.name);
  const section = operator.getByRole("region", { name: "Support access" });
  const ask = async () => {
    await section.getByRole("button", { name: "Request support access" }).click();
    await operator.getByLabel("Reason").fill(reason);
    await operator.getByRole("button", { name: "Send request" }).click();
  };
  await ask();
  await expect(section.getByText("pending", { exact: true })).toBeVisible();

  // the first test's request was mailed too: wait for this one's
  let mail = "";
  await expect.poll(async () => (mail = await mailTo(people.owner.email, "Support access requested"))).toContain(reason);
  expect(mail).toContain(people.operator.email);
  const link = linkIn(mail, MATURA);
  expect(link).toBe(`${MATURA}${settings}`);

  const admin = await as("admin");
  await visit(admin, `/t/${tenant.id}/settings`, "Settings");
  await expect(admin.getByRole("region", { name: "Support access request" })).toContainText(reason);
  await expect(admin.getByRole("row", { name: new RegExp(reason) })).toContainText("pending");
  // the rest of Settings has the security policy, which admins change
  for (const part of [admin.getByRole("region", { name: "Support access", exact: true }), admin.getByRole("region", { name: "Support access request" })]) {
    await expect(part.getByRole("button")).toHaveCount(0);
    await expect(part.getByRole("combobox")).toHaveCount(0);
  }

  const owner = await as("owner");
  await visit(owner, `/t/${tenant.id}/members`, "Members"); // the banner is on every page
  const banner = owner.getByRole("region", { name: "Support access request" });
  await banner.getByRole("button", { name: "Approve" }).click();
  await expect(banner).toHaveCount(0);
  await expect(owner.getByText("Support access approved")).toBeVisible(); // the banner goes before the server answers

  await operator.reload();
  await expect(section.getByText(/^active until /)).toBeVisible();
  await section.getByRole("link", { name: "Open organisation" }).click();
  await loaded(operator, tenant.name);
  await expect(operator.getByRole("note")).toContainText(/Support access until/);

  await owner.goto(link);
  await loaded(owner, "Settings");
  const row = owner.getByRole("row", { name: new RegExp(reason) });
  await expect(row).toContainText(`approved by ${people.owner.email}`);
  await row.getByRole("button", { name: "Revoke" }).click();
  await expect(row).toContainText("revoked");
  // the operator's open page notices within its 15 s look at the access, without a reload
  await expect(operator.getByRole("note")).not.toContainText("Support access until", { timeout: 20_000 });
  await operator.getByRole("navigation", { name: "Main" }).getByRole("link", { name: "Members", exact: true }).click();
  await expect(operator.getByText("Support access needed")).toBeVisible();
  await expect(operator.getByText(people.member.email)).toHaveCount(0);

  const policy = async (label: string) => {
    await owner.getByRole("group", { name: "Who may open this organisation" }).getByRole("radio", { name: label }).check();
    await owner.getByRole("button", { name: "Save support access" }).click();
    const saved = owner.getByRole("status").filter({ hasText: "Support access setting saved" });
    await expect(saved).toBeVisible();
    await saved.getByRole("button", { name: "Dismiss" }).click(); // the next save shows its own
    await expect(saved).toBeHidden();
  };
  await policy("Off");
  try {
    await visit(operator, `/operator/tenants/${tenant.id}`, tenant.name);
    await expect(operator.getByText("This organisation does not allow support access.")).toBeVisible();
    await expect(operator.getByRole("button", { name: "Request support access" })).toHaveCount(0);
  } finally {
    await policy("With an owner's approval");
  }
});
