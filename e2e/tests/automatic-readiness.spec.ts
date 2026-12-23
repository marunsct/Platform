// SPDX-License-Identifier: Apache-2.0
// Automatic readiness (ADR 0012 §18): an app that keeps its data in shared tables and says nothing about `ready` needs
// no call to :ready, so its tile opens as soon as an organisation enables it. The same organisation's Apps page shows
// how the app keeps organisations apart, and the operator's Deletions page renders.
import { api, keycloakAdmin } from "../support/api";
import { MATURA } from "../support/env";
import { personWith, tokenOf } from "../support/people";
import { expect, loaded, signIn, stateFile, test, visit } from "../support/portal";

test("an app with the default manifest is ready for an organisation at once, and the data pages render", async ({ browser, fresh, as }) => {
  test.setTimeout(120_000);
  const run = Date.now().toString(36);
  const slug = `autoready-${run}`;
  const name = `Autoready ${run}`;
  await (await keycloakAdmin()).createAppClient(slug, "http://localhost:7799");
  const context = await browser.newContext({ baseURL: MATURA, storageState: stateFile("operator") });
  const operator = api(await tokenOf(await context.newPage()));
  await context.close();
  await operator("PUT", `/admin/v1/apps/${slug}`, {
    slug,
    name,
    auth: { redirect_uris: ["http://localhost:7799/*"], public_client: true },
    roles: [{ name: "viewer", permissions: ["doc.read"] }],
    default_role: "viewer",
    owner_role: "viewer",
    tenancy: { modes: ["shared"], managers: ["app"] }, // no `ready`: Matura marks storage ready itself
    launch: { url: "http://localhost:7799/login?tenant={tenant}", description: "Opens at once" },
  });
  const person = await personWith(browser, "autoready", ["Ready"]);
  const [org] = person.orgs;
  await person.api("PUT", `/v1/tenants/${org!.id}/apps/${slug}`);

  const page = await fresh();
  await page.goto(`${MATURA}/portal/t/${org!.id}`);
  await signIn(page, person.email);
  // the app never called :ready
  await expect(page.getByRole("list", { name: "Apps" }).getByRole("link", { name: `Open ${name}` })).toBeVisible({ timeout: 30_000 });

  await visit(page, `/t/${org!.id}/apps`, "App access");
  await expect(page.getByRole("region", { name: `How ${name} keeps organisations apart` })).toBeVisible();

  const operatorPage = await as("operator");
  await visit(operatorPage, "/operator/deletions", "Deletions");
  await loaded(operatorPage, "Deletions");
});
