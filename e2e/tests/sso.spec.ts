// SPDX-License-Identifier: Apache-2.0
// Single sign-on set up in the portal against matura-mockidp. A domain is verified by DNS, which a test cannot
// publish, so the test marks it verified in the database.
import { execFileSync } from "node:child_process";
import { api } from "../support/api";
import { MATURA, MOCKIDP, PSQL } from "../support/env";
import { expect, loaded, seed, test, visit } from "../support/portal";

const DOMAIN = "sso.e2e.test"; // the mock identity provider's people (e2e/compose.yaml)

function sql(query: string) {
  const [cmd, ...args] = PSQL.split(/\s+/);
  execFileSync(cmd!, [...args, "-v", "ON_ERROR_STOP=1", "-tAc", query], { stdio: "pipe" });
}

test("owner connects an identity provider; its people sign in and join", async ({ as, fresh, problems }) => {
  test.skip(!PSQL, "MATURA_E2E_PSQL is not set");
  const { run } = seed();
  const page = await as("owner");
  await page.goto("/portal/account");
  await loaded(page, "My account");
  const token = page.waitForResponse((r) => r.url().endsWith("/protocol/openid-connect/token") && r.ok())
    // its body is read at once: once the page navigates on, the browser no longer has it
    .then((r) => r.json() as Promise<{ access_token: string }>);
  await page.reload();
  const owner = api((await token).access_token);
  const tenant = await owner("POST", "/v1/tenants", { slug: `sso-${run}`, name: `SSO ${run}` });
  sql(`DELETE FROM tenant_domain WHERE domain = '${DOMAIN}'`); // a kept stack: an earlier run's claim

  problems.expectHttp(404, /\/sso$/); // not connected yet
  problems.expectHttp(422, /domains\/.*verify/); // no DNS record
  await visit(page, `/t/${tenant.id}/sso`, "Single sign-on");
  await page.getByRole("button", { name: "Add domain" }).click();
  await page.getByRole("dialog").getByLabel("Domain").fill(DOMAIN);
  await page.getByRole("dialog").getByRole("button", { name: "Add" }).click();
  await expect(page.getByText("not verified", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Check now" }).click();
  await expect(page.getByText(`${DOMAIN} is not verified yet`)).toBeVisible();
  await expect(page.locator("main p.text-danger")).toBeVisible(); // the card shows the check's error

  sql(`UPDATE tenant_domain SET verified_at = now() WHERE tenant_id = '${tenant.id}' AND domain = '${DOMAIN}'`);
  await page.reload();
  await loaded(page, "Single sign-on");
  // the domain's date, not the section "Verified domains" (redesign §7.2) that ends with it
  await expect(page.getByText(/^Verified (?!domains).*\d{4}$/)).toBeVisible();

  await page.getByRole("button", { name: "Connect an identity provider" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("Name shown on the sign-in page").fill("Mock IdP");
  await dialog.getByLabel("Issuer URL").fill(`${MOCKIDP}/.well-known/openid-configuration`);
  await dialog.getByLabel("Client ID").fill("matura");
  await dialog.getByLabel("Client secret").fill("matura-secret");
  await dialog.getByRole("button", { name: "Connect" }).click();
  await expect(page.getByText("Identity provider connected")).toBeVisible({ timeout: 20_000 });
  const hint = `t-sso-${run}`;
  await expect(page.getByText(hint, { exact: true })).toBeVisible();

  // the portal starts the sign-in; the app would add kc_idp_hint, here the test does
  const person = await fresh();
  await person.goto(`/portal/t/${tenant.id}`);
  await expect(person.locator("#kc-login")).toBeVisible();
  const url = new URL(person.url());
  url.searchParams.set("kc_idp_hint", hint);
  await person.goto(url.toString());
  await loaded(person, tenant.name);
  await expect(person.getByText("you: member")).toBeVisible();
  expect(person.url().startsWith(MATURA)).toBe(true);

  await page.getByRole("button", { name: "Disconnect" }).click();
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByText(hint, { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Disconnect" }).click();
  await dialog.getByRole("button", { name: "Disconnect" }).click();
  await expect(page.getByRole("button", { name: "Connect an identity provider" })).toBeVisible();

  await page.getByRole("button", { name: "Remove" }).click();
  await dialog.getByRole("button", { name: "Remove" }).click();
  await expect(page.getByText("No domains yet")).toBeVisible();
});
