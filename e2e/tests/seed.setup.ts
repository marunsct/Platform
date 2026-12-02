// SPDX-License-Identifier: Apache-2.0
// Seeds one organisation per run: an operator, and an owner, an admin and a member who each signed in to the portal
// through Keycloak. Their browser state is kept so that later tests sign in again without the form.
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { test as setup, type Browser, type Page } from "@playwright/test";
import { api, keycloakAdmin } from "../support/api";
import { MATURA } from "../support/env";
import { AUTH_DIR, enrolSecondFactor, expect, signIn, stateFile, type Role, type Seed } from "../support/portal";

/** Signs in through the form, keeps the browser state and returns the access token the portal received. */
async function firstSignIn(browser: Browser, role: Role, email: string): Promise<string> {
  const context = await browser.newContext({ baseURL: MATURA });
  const page: Page = await context.newPage();
  const token = page.waitForResponse((r) => r.url().endsWith("/protocol/openid-connect/token") && r.ok())
    // its body is read at once: once the page navigates on, the browser no longer has it
    .then((r) => r.json() as Promise<{ access_token: string }>);
  await page.goto("/portal/account");
  await signIn(page, email);
  // the shipped realm asks an operator for a second factor (plan 23, D4); nobody else is asked
  if (role === "operator") await enrolSecondFactor(page);
  await expect(page.getByRole("heading", { level: 1, name: "My account" })).toBeVisible();
  await expect(page.getByText("verified", { exact: true })).toBeVisible(); // maturad has made the account
  const { access_token } = await token;
  const { acr } = JSON.parse(Buffer.from(access_token.split(".")[1], "base64url").toString());
  expect(acr, `the level of ${role}'s sign-in`).toBe(role === "operator" ? "2" : "1");
  await context.storageState({ path: stateFile(role) });
  await context.close();
  return access_token;
}

setup("seed an organisation with an owner, an admin and a member", async ({ browser }) => {
  setup.setTimeout(120_000);
  mkdirSync(AUTH_DIR, { recursive: true });
  const run = Date.now().toString(36).slice(-6);
  const people = Object.fromEntries(
    (["operator", "owner", "admin", "member"] as const).map((r) => {
      const first = r[0]!.toUpperCase() + r.slice(1);
      return [r, { email: `${r}-${run}@portal.e2e.test`, name: first }];
    }),
  ) as Seed["people"];

  const kc = await keycloakAdmin();
  const tokens = {} as Record<Role, string>;
  for (const [role, p] of Object.entries(people) as [Role, Seed["people"][Role]][]) {
    await kc.createUser(p.email, p.name, role === "operator");
    tokens[role] = await firstSignIn(browser, role, p.email);
  }

  const operator = api(tokens.operator);
  const owner = api(tokens.owner);
  await operator("PUT", "/admin/v1/apps/agentcanvas", JSON.parse(readFileSync(new URL("../fixtures/agentcanvas-manifest.json", import.meta.url), "utf8")));
  const tenant = await owner("POST", "/v1/tenants", { slug: `portal-${run}`, name: `Portal ${run}` });
  await owner("PUT", `/v1/tenants/${tenant.id}/apps/agentcanvas`);
  for (const role of ["admin", "member"] as const) {
    const invitation = await owner("POST", `/v1/tenants/${tenant.id}/invitations`, { email: people[role].email, tenant_role: role });
    const invitationToken = new URL(invitation.accept_url).searchParams.get("token");
    await api(tokens[role])("POST", "/v1/invitations:accept", { token: invitationToken });
  }
  writeFileSync(`${AUTH_DIR}seed.json`, JSON.stringify({ run, tenant, people } satisfies Seed, null, 2));
});
