// SPDX-License-Identifier: Apache-2.0
// An app's roles are edited in the operator area; a tenant's Roles page only shows them.
import { expect, loaded, seed, test, visit } from "../support/portal";

test("operator: creates, edits and deletes an app's role without opening a tenant", async ({ as, problems }) => {
  const { run, tenant } = seed();
  problems.expectHttp(403, /\/v1\/tenants\/[^/]+\/apps$/); // which apps the organisation enabled is its own business
  const role = `e2e-${run}`;
  const page = await as("operator");
  await visit(page, "/operator/apps", "Apps");
  await page.getByRole("link", { name: "AgentCanvas" }).click();
  await page.getByRole("button", { name: "New role" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("Name").fill(role);
  await dialog.getByRole("button", { name: "Create role" }).click();
  await expect(page.getByText(`Role ${role} created`)).toBeVisible();
  const card = page.locator("main").getByRole("group", { name: role, exact: true });
  await card.getByRole("button", { name: "Edit" }).click();
  await dialog.getByLabel("Description").fill("made by a browser test");
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(card).toContainText("made by a browser test");

  // an organisation's Roles page shows the role, with nothing to change it
  await visit(page, `/t/${tenant.id}/roles`, "Roles");
  await expect(page.locator("main")).toContainText(role);
  await expect(page.locator("main").getByRole("button", { name: /^(New role|Edit|Delete)$/ })).toHaveCount(0);

  await page.getByRole("link", { name: "Edit roles under Installation" }).click();
  await page.getByRole("link", { name: "AgentCanvas" }).click();
  await card.getByRole("button", { name: "Delete" }).click();
  await dialog.getByRole("button", { name: "Delete" }).click();
  await expect(card).toHaveCount(0);
});

test("operator: registers an app from a pasted manifest, and gives it a secret and a webhook", async ({ as }) => {
  const { run, tenant } = seed();
  const slug = `pasted-${run}`;
  // no database "main": the app's pages and the organisation's cope with an empty tenancy
  const manifest = {
    slug,
    name: `Pasted ${run}`,
    auth: { redirect_uris: ["http://localhost:7799/*"], public_client: true },
    roles: [{ name: "viewer", permissions: ["report.read"] }],
    default_role: "viewer",
    services: [{ name: "warehouse", kind: "postgres", modes: ["schema"], manager: "app" }],
    conformance: { webhook_path: "/events", resources: [{ name: "reports" }] },
  };
  const page = await as("operator");
  await visit(page, "/operator/apps", "Apps");
  const dialog = page.getByRole("dialog");
  const preview = async (text: string) => {
    await dialog.getByLabel("Manifest").fill(text);
    await dialog.getByRole("button", { name: "Preview changes" }).click();
  };
  await page.getByRole("button", { name: "Register app" }).click();
  await preview(JSON.stringify(manifest, null, 2));
  await expect(dialog.getByRole("status")).toContainText("registers");
  await expect(dialog.getByRole("row", { name: /default_role added/ })).toBeVisible();
  await dialog.getByRole("button", { name: "Register" }).click();
  await loaded(page, manifest.name);
  await expect(page.locator("main")).toContainText("warehouse (schema)");

  // the same manifest again: no change
  await page.getByRole("button", { name: "Update from manifest" }).click();
  await preview(JSON.stringify(manifest));
  await expect(dialog.getByRole("status").filter({ hasText: "No changes" })).toBeVisible();
  await expect(dialog.getByRole("button", { name: "Apply changes" })).toBeDisabled();
  await preview(JSON.stringify({ ...manifest, name: `Renamed ${run}` }));
  await expect(dialog.getByRole("row", { name: /^name changed/ })).toBeVisible();
  await dialog.getByRole("button", { name: "Apply changes" }).click();
  await loaded(page, `Renamed ${run}`);

  const secrets = page.getByRole("region", { name: "Secrets" });
  await secrets.getByRole("button", { name: "New secret" }).click();
  await dialog.getByLabel("Label").fill("browser test");
  await dialog.getByRole("button", { name: "Create secret" }).click();
  const secret = await dialog.getByLabel("Secret", { exact: true }).inputValue();
  expect(secret).toMatch(/^mts_/);
  await dialog.getByRole("button", { name: "I have copied it" }).click();
  await expect(page.locator("body")).not.toContainText(secret);
  await secrets.getByRole("button", { name: "Revoke" }).click();
  await dialog.getByRole("button", { name: "Revoke" }).click();
  await expect(secrets).toContainText("revoked");

  const hooks = page.getByRole("region", { name: "Webhooks" });
  const url = `http://maturad:6001/nowhere-${run}`;
  await hooks.getByRole("button", { name: "Add webhook" }).click();
  await dialog.getByLabel("Address").fill(url);
  await dialog.getByRole("button", { name: "Add webhook" }).click();
  await expect(dialog.getByLabel("Signing key")).toHaveValue(/^whsec_/);
  await dialog.getByRole("button", { name: "I have copied it" }).click();
  const hook = hooks.getByRole("group", { name: url });
  await hook.getByRole("button", { name: "Test" }).click();
  await expect(hook.getByRole("status")).toContainText("Test failed");
  await hook.getByRole("button", { name: "Disable" }).click();
  await expect(hook.getByRole("button", { name: "Enable" })).toBeVisible();
  await hook.getByRole("button", { name: "Delete" }).click();
  await dialog.getByRole("button", { name: "Delete" }).click();
  await expect(hook).toHaveCount(0);

  // an organisation enables it: it is listed on the app's page, with no placement on its own
  const operator = page;
  const owner = await as("owner");
  await visit(owner, `/t/${tenant.id}/apps`, "App access");
  const card = owner.getByRole("region", { name: `Renamed ${run}`, exact: true });
  await card.getByRole("button", { name: "Enable" }).click();
  await owner.getByRole("dialog").getByRole("button", { name: "Enable" }).click();
  await expect(card).toContainText("enabled");
  await visit(operator, `/operator/apps/${slug}`, `Renamed ${run}`);
  await expect(operator.getByRole("region", { name: "Organisations using it" })).toContainText(tenant.name);
  await card.getByRole("button", { name: "Disable" }).click();
  await owner.getByRole("dialog").getByRole("button", { name: "Disable" }).click();
});
