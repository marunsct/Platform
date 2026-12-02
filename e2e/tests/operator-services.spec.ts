// SPDX-License-Identifier: Apache-2.0
// Linked services: an operator registers an instance and tests it, an app with two services is enabled, and its
// bindings show to the organisation's admin and to the operator.
import { api } from "../support/api";
import { expect, test, visit } from "../support/portal";
import { personWith, tokenOf } from "../support/people";

test("operator: registers an instance; an app's bindings show to the organisation's admin and the operator", async ({ browser, as, fresh, problems }) => {
  test.setTimeout(120_000);
  problems.expectHttp(422, /\/admin\/v1\/service-instances\//); // removing an instance that bindings use
  const stamp = Date.now().toString(36).slice(-6);
  const instance = `pg-${stamp}`;
  const slug = `svc-${stamp}`;
  const page = await as("operator");
  const operator = api(await tokenOf(page));
  try {
    await visit(page, "/operator/services", "Services");
    await page.getByRole("button", { name: "Register instance" }).click();
    await page.getByLabel("Kind").selectOption("postgres");
    await page.getByLabel("Name").fill(instance);
    await page.getByLabel("Host").fill("postgres"); // the Compose stack's own server, development passwords
    await page.getByLabel("Admin user").fill("postgres");
    await page.getByLabel("Admin password").fill("postgres-dev");
    await page.getByLabel("TLS").selectOption("disable");
    await page.getByRole("button", { name: "Register", exact: true }).click();
    const row = page.getByRole("row", { name: new RegExp(instance) });
    await row.getByRole("button", { name: "Test" }).click();
    await expect(row.getByRole("status")).toContainText("Usable: postgresql");

    // an app with a database and a cache; no Valkey instance is registered, so the cache's binding waits
    await operator("PUT", `/admin/v1/apps/${slug}`, {
      slug, name: `Services ${stamp}`, auth: { public_client: true }, default_role: "user",
      roles: [{ name: "user", permissions: ["a.read"] }],
      services: [{ name: "main", kind: "postgres", manager: "platform" }, { name: "cache", kind: "valkey", manager: "platform" }],
    });
    const owner = await personWith(browser, "svc", ["Services"]);
    const org = owner.orgs[0]!;
    await owner.api("PUT", `/v1/tenants/${org.id}/apps/${slug}`);
    await expect
      .poll(async () => (await owner.api("GET", `/v1/tenants/${org.id}/bindings`)).items.map((b: { service: string; state: string }) => `${b.service} ${b.state}`).join(), { timeout: 30_000 })
      .toContain("main provisioned");

    const mine = await fresh();
    await mine.context().addCookies(owner.cookies);
    await visit(mine, `/t/${org.id}/apps`, "App access");
    const services = mine.getByRole("region", { name: `Services of Services ${stamp}` });
    await expect(services.getByRole("row", { name: /^main \(postgres\)/ })).toContainText(`provisionedshared, managed by the platform${slug.replace("-", "_")}_shared`);
    await expect(services.getByRole("row", { name: /^cache \(valkey\)/ })).toContainText(/requested|failed/);

    await visit(page, `/operator/tenants/${org.id}`, org.name);
    const placements = page.getByRole("region", { name: "Data placements" });
    await expect(placements.getByRole("row", { name: /main \(postgres\)/ })).toContainText("provisioned");
    await expect(placements.getByRole("row", { name: /cache \(valkey\)/ })).toContainText("valkey");

    await visit(page, "/operator/services", "Services");
    await row.getByRole("button", { name: "Remove" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Remove" }).click();
    await expect(page.getByText(`Couldn't remove ${instance}`)).toBeVisible(); // a binding is on it
  } finally {
    // the instance takes no other test's bindings
    const made = (await operator("GET", "/admin/v1/service-instances")).items.find((i: { name: string }) => i.name === instance);
    if (made) await operator("PATCH", `/admin/v1/service-instances/${made.id}`, { status: "draining" });
  }
});
