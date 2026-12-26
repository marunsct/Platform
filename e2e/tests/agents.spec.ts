// SPDX-License-Identifier: Apache-2.0
import { api, appApi, clientCredentials } from "../support/api";
import { REALM } from "../support/env";
import { tokenOf } from "../support/people";
import { clickBackdrop, expect, seed, test, visit, type Role } from "../support/portal";

for (const role of ["owner", "admin"] as Role[]) {
  test(`${role}: create an agent, rotate its secret and delete it`, async ({ as }) => {
    const { tenant } = seed();
    const page = await as(role);
    await visit(page, `/t/${tenant.id}/agents`, "Agents");
    const name = `Reporter ${role}`;

    // the page header's: while there is no agent the empty state offers the same action (redesign §6, EmptyState)
    await page.getByRole("button", { name: "New agent" }).first().click();
    await page.getByRole("dialog").getByLabel("Name").fill(name);
    // a role in the request itself, where an app is enabled
    const inApp = page.getByRole("dialog").getByRole("combobox", { name: /^Role in / }).first();
    await expect(inApp.locator("option").nth(1)).toBeAttached();
    await inApp.selectOption({ index: 1 });
    await page.getByRole("dialog").getByRole("button", { name: "Create" }).click();
    const credentials = page.getByRole("dialog").filter({ hasText: `Credentials for ${name}` });
    await expect(credentials).toBeVisible();
    await expect(credentials).toContainText(`Token endpoint: ${REALM}/protocol/openid-connect/token`);
    const clientId = await credentials.getByLabel("Client ID").inputValue();
    const first = await credentials.getByLabel("Client secret").inputValue();
    const request = credentials.getByRole("group", { name: "Token request" });
    await expect(request).toContainText(`-d client_id=${clientId}`);
    await expect(request).toContainText(`-d client_secret=${first}`);
    // sent as it stands, it gets a token for the app of that role
    const fields = [...(await request.innerText()).matchAll(/-d (\S+)/g)].map((m) => m[1]).join("&");
    const answer = await fetch(`${REALM}/protocol/openid-connect/token`, { method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded" }, body: fields });
    expect(answer.status, "the copied request").toBe(200);
    await expect(request).toContainText(/-d matura_app=\S+/);
    await clickBackdrop(page); // the secret is shown once: a stray click must not lose it, nor Escape, however often
    for (let i = 0; i < 3; i++) await page.keyboard.press("Escape");
    await expect(credentials).toBeVisible();
    await credentials.getByRole("button", { name: "Done" }).click();
    await expect(credentials).toBeHidden();
    await expect(page.locator("body")).not.toContainText(first);
    expect(await clientCredentials(clientId, first)).toBe(200);

    const row = page.getByRole("row", { name: new RegExp(name) });
    const confirm = page.getByRole("dialog").filter({ hasText: `Rotate the secret of ${name}?` });
    await row.getByRole("button", { name: "Rotate" }).click();
    await confirm.getByRole("button", { name: "Cancel" }).click();
    await expect(confirm).toBeHidden();
    await row.getByRole("button", { name: "Rotate" }).click();
    await page.keyboard.press("Escape");
    await expect(confirm).toBeHidden();
    expect(await clientCredentials(clientId, first), "cancelling leaves the secret alone").toBe(200);

    await row.getByRole("button", { name: "Rotate" }).click();
    await confirm.getByRole("button", { name: "Rotate secret" }).click();
    await expect(credentials).toBeVisible();
    const second = await credentials.getByLabel("Client secret").inputValue();
    expect(second).not.toBe(first);
    await clickBackdrop(page);
    await expect(credentials).toBeVisible();
    await credentials.getByRole("button", { name: "Done" }).click();
    expect(await clientCredentials(clientId, first), "the old secret").toBe(401);
    expect(await clientCredentials(clientId, second), "the new secret").toBe(200);

    await row.getByRole("button", { name: "Change roles" }).click();
    const roles = page.getByRole("dialog").filter({ hasText: `Roles of ${name}` });
    const held = roles.getByRole("combobox", { name: /^Role in / }).first();
    await expect(held).not.toHaveValue("");
    await held.selectOption({ label: "No role" });
    await roles.getByRole("button", { name: "Save" }).click();
    await expect(roles).toBeHidden();
    await expect(row).not.toContainText(/[a-z0-9-]+: [a-z]/); // "app: role"

    await row.getByRole("button", { name: "Deactivate" }).click();
    await page.getByRole("dialog", { name: /^Deactivate / }).getByRole("button", { name: "Deactivate" }).click();
    await expect(row.getByText("deactivated")).toBeVisible();
    await row.getByRole("button", { name: "Reactivate" }).click();
    await expect(row.getByText("active", { exact: true })).toBeVisible();

    // the copied request got it a token, and the drawer says so; what it is refused is on record
    await expect(row).toContainText(/this minute|minutes? ago/);
    await expect.poll(() => clientCredentials(clientId, second), { message: "Keycloak takes the reactivated agent" }).toBe(200);
    const refused = await fetch(`${REALM}/protocol/openid-connect/token`, {
      method: "POST",
      headers: { "Content-Type": "application/x-www-form-urlencoded" },
      body: new URLSearchParams({ grant_type: "client_credentials", client_id: clientId, client_secret: second, matura_app: "no-such-app" }),
    });
    expect(refused.status, "a token for no app").toBeGreaterThanOrEqual(400);
    await row.getByRole("button", { name: "Activity" }).click();
    const activity = page.getByRole("dialog", { name: `Activity of ${name}` });
    await activity.getByRole("combobox", { name: "Show" }).selectOption({ label: "Refused" });
    await expect(activity.getByText(`A token for the agent ${name} was refused: unknown audience.`)).toBeVisible();
    await activity.getByRole("tab", { name: "People's decisions" }).click();
    await expect(activity.getByText("No app has asked or reported")).toBeVisible();
    await activity.getByRole("button", { name: "Done" }).click();
    await expect(activity).toBeHidden();

    await row.getByRole("button", { name: `More actions for ${name}` }).click();
    await page.getByRole("menuitem", { name: "Delete" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Delete" }).click();
    await expect(row).toHaveCount(0);
    expect(await clientCredentials(clientId, second), "a deleted agent's secret").toBe(401);
  });
}

test("an API key made on My account works at its app until it is revoked", async ({ as }) => {
  const { tenant } = seed();
  const operator = api(await tokenOf(await as("operator")));
  const secret = await operator<{ client_id: string; secret: string }>("POST", "/admin/v1/apps/agentcanvas/secrets", { label: "API key test" });
  const verify = (key: string) => appApi(secret.client_id, secret.secret)("POST", "/v1/apps/agentcanvas/api-keys:verify", { key });
  const page = await as("owner");
  await visit(page, "/account", "My account");

  await page.getByRole("button", { name: "New key" }).click();
  const form = page.getByRole("dialog").filter({ hasText: "New API key" });
  await form.getByLabel("Organisation").selectOption(tenant.id);
  await form.getByLabel("App", { exact: true }).selectOption("agentcanvas");
  await form.getByLabel("Name").fill("nightly export");
  const first = form.getByRole("checkbox").first();
  await expect(first).not.toBeChecked();
  await first.check();
  await form.getByRole("button", { name: "Make key" }).click();
  const shown = page.getByRole("dialog").filter({ hasText: "The API key nightly export" });
  const key = await shown.getByLabel("API key", { exact: true }).inputValue();
  expect(key).toMatch(/^mk_[A-Za-z0-9_-]{43}$/);
  await page.keyboard.press("Escape");
  await expect(shown).toBeVisible();
  await shown.getByRole("button", { name: "I have copied it" }).click();
  await expect(shown).toBeHidden();
  await expect(page.locator("body")).not.toContainText(key);

  const answer = await verify(key);
  expect(answer).toMatchObject({ active: true, principal: { tid: tenant.id, kind: "human", api_key: { name: "nightly export" } } });
  expect(answer.principal.perms).toHaveLength(1);

  const row = page.getByRole("row", { name: /nightly export/ });
  await expect(row).toContainText(`${key.slice(0, 11)}…`);
  await row.getByRole("button", { name: /Revoke/ }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Revoke key" }).click();
  await expect(row).toHaveCount(0);
  expect(await verify(key)).toEqual({ active: false });
});
