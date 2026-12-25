// SPDX-License-Identifier: Apache-2.0
// Single sign-on set up in the portal against matura-mockidp. A domain is verified by DNS, which a test cannot
// publish, so the test marks it verified in the database.
import { execFileSync } from "node:child_process";
import { api } from "../support/api";
import { MATURA, MOCKIDP, PSQL, SAMLIDP } from "../support/env";
import { expect, loaded, seed, test, visit } from "../support/portal";
import { nextToken } from "../support/tokens";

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
  const { token } = await nextToken(page);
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

  // the set-up steps have the values before anything is connected, and lead to the form
  const hint = `t-sso-${run}`;
  const dialog = page.getByRole("dialog");
  await page.getByRole("button", { name: "Set-up steps" }).click();
  await dialog.getByRole("tab", { name: "OpenID Connect" }).click();
  const redirect = new RegExp(`https?://\\S+/broker/${hint}/endpoint`).exec(await dialog.getByLabel("Message for your IT administrator").inputValue())?.[0];
  expect(redirect).toBeTruthy();
  await dialog.getByRole("button", { name: "Enter the client's values" }).click();
  await dialog.getByLabel("Name shown on the sign-in page").fill("Mock IdP");
  await dialog.getByLabel("Issuer URL").fill(`${MOCKIDP}/.well-known/openid-configuration`);
  await dialog.getByLabel("Client ID").fill("matura");
  await dialog.getByLabel("Client secret").fill("matura-secret");
  await dialog.getByRole("button", { name: "Connect" }).click();
  await expect(page.getByText("Identity provider connected")).toBeVisible({ timeout: 20_000 });
  await expect(page.getByText(hint, { exact: true })).toBeVisible();
  await expect(page.getByText(redirect!, { exact: true })).toBeVisible();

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

const FILE_DOMAIN = "saml-file.test"; // Filip's, at the SAML mock (e2e/compose.yaml)

test("owner connects SAML with the provider's metadata file; its people sign in, and their groups give roles", async ({ as, fresh, problems }) => {
  test.skip(!PSQL, "MATURA_E2E_PSQL is not set");
  test.slow(); // three sign-ins
  const { run } = seed();
  const page = await as("owner");
  await page.goto("/portal/account");
  await loaded(page, "My account");
  const { token } = await nextToken(page);
  await page.reload();
  const owner = api((await token).access_token);
  const tenant = await owner("POST", "/v1/tenants", { slug: `saml-${run}`, name: `SAML ${run}` });
  sql(`DELETE FROM tenant_domain WHERE domain = '${FILE_DOMAIN}'`); // a kept stack: an earlier run's claim
  sql(
    `INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, version) VALUES ('${tenant.id}', '${FILE_DOMAIN}', 'c', now(), nextval('matura_version_seq'))`,
  );
  const metadata = await fetch(`${SAMLIDP}/saml/metadata`);
  expect(metadata.ok).toBe(true);

  problems.expectHttp(404, /\/sso$/); // not connected yet
  await visit(page, `/t/${tenant.id}/sso`, "Single sign-on");
  await page.getByRole("button", { name: "Connect an identity provider" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("Protocol").selectOption("saml");
  await dialog.getByLabel("Name shown on the sign-in page").fill("Mock SAML");
  await dialog.getByRole("radio", { name: "File" }).check();
  await dialog.getByLabel("Metadata file").setInputFiles({ name: "metadata.xml", mimeType: "text/xml", buffer: Buffer.from(await metadata.arrayBuffer()) });
  await dialog.getByRole("button", { name: "Connect" }).click();
  await expect(page.getByText("Identity provider connected")).toBeVisible({ timeout: 20_000 });
  await expect(page.getByText(/^Metadata: uploaded on /)).toBeVisible();
  await expect(page.getByText(/signing certificate expires on /)).toBeVisible();

  // another name, and the metadata Keycloak read stays: the sign-in below goes through it
  await page.getByRole("button", { name: "Edit" }).click();
  await dialog.getByLabel("Name shown on the sign-in page").fill("Mock SAML renamed");
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Mock SAML renamed", { exact: true })).toBeVisible();

  const signsIn = async () => {
    const person = await fresh();
    await person.goto(`/portal/t/${tenant.id}`);
    await expect(person.locator("#kc-login")).toBeVisible();
    const url = new URL(person.url());
    url.searchParams.set("kc_idp_hint", `t-saml-${run}`);
    await person.goto(url.toString());
    await person.getByRole("button", { name: /filip@saml-file\.test/ }).click(); // the mock's pick list
    return person;
  };
  const person = await signsIn();
  await loaded(person, tenant.name);
  await expect(person.getByText("you: member")).toBeVisible();

  // roles from the groups in the sign-in: once single sign-on is required, and while directory sync is off
  const field = dialog.getByLabel("Groups claim or attribute");
  const base = `/v1/tenants/${tenant.id}`;
  await owner("PUT", `${base}/apps/agentcanvas`);
  await owner("POST", `${base}/scim/group-mappings`, { group: "designers", app: "agentcanvas", role: "builder" });
  const edit = async () => {
    await page.reload();
    await loaded(page, "Single sign-on");
    await page.getByRole("button", { name: "Edit" }).click();
  };
  await edit();
  await expect(field).toBeDisabled();
  await expect(dialog.getByText(/^Turn on Require single sign-on first/)).toBeVisible();
  await owner("PATCH", `${base}/sso`, { sso_only: true });
  const sync = await owner("POST", `${base}/scim/tokens`, { name: "sync" });
  await edit();
  await expect(dialog.getByText("Directory sync is on, so groups come from there.")).toBeVisible();
  await expect(field).toBeDisabled();
  await owner("DELETE", `${base}/scim/tokens/${sync.id}`);
  await edit();
  await field.fill("groups");
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("0 people have groups from their last sign-in.")).toBeVisible({ timeout: 20_000 });

  const sends = async (...groups: string[]) => {
    const body = new URLSearchParams([["user", "filip@saml-file.test"], ...groups.map((g) => ["group", g])]);
    expect((await fetch(`${SAMLIDP}/groups`, { method: "POST", body })).status).toBe(204);
  };
  // Filip's, as the member's page has them: the launcher shows members only apps with a launch address
  const roles = async (): Promise<string[]> => {
    const { items } = await owner("GET", `${base}/members`);
    const filip = items.find((m: { email?: string }) => m.email === "filip@saml-file.test");
    const { apps } = await owner("GET", `${base}/members/${filip.user_id}/access`);
    return apps.flatMap((a: { roles: { role: string }[] }) => a.roles.map((x) => x.role));
  };
  await sends("Designers", "Everyone");
  const designer = await signsIn();
  await loaded(designer, tenant.name);
  expect(await roles()).toEqual(["builder"]);
  await page.reload();
  await expect(page.getByText("1 person has groups from their last sign-in.")).toBeVisible();
  await expect(page.getByRole("list", { name: "Groups that arrived" })).toContainText("Designers · 1 person");
  await sends("Everyone");
  const former = await signsIn();
  await loaded(former, tenant.name);
  expect(await roles()).toEqual([]);

  await page.getByRole("button", { name: "Disconnect" }).click();
  await dialog.getByRole("button", { name: "Disconnect" }).click();
  await expect(page.getByRole("button", { name: "Connect an identity provider" })).toBeVisible();
  await sends();
  sql(`DELETE FROM tenant_domain WHERE domain = '${FILE_DOMAIN}'`);
});
