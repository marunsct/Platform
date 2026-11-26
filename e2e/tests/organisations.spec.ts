// SPDX-License-Identifier: Apache-2.0
// Choosing an organisation in the portal (technical specification §5.3): the page after sign-in, links by address
// name and links into someone else's organisation.
import AxeBuilder from "@axe-core/playwright";
import type { Browser, Page } from "@playwright/test";
import { api, keycloakAdmin } from "../support/api";
import { MATURA } from "../support/env";
import { expect, loaded, seed, signIn, test } from "../support/portal";

export interface Org { id: string; slug: string; name: string }

/** A new person (an operator if asked) with organisations of their own, made through the API with their own token. */
async function personWith(browser: Browser, who: string, names: string[], operator = false) {
  const { run } = seed();
  const stamp = Date.now().toString(36).slice(-5);
  const email = `${who}-${run}-${stamp}@portal.e2e.test`;
  await (await keycloakAdmin()).createUser(email, who, operator);
  const context = await browser.newContext({ baseURL: MATURA });
  const page = await context.newPage();
  const response = page.waitForResponse((r) => r.url().endsWith("/protocol/openid-connect/token") && r.ok());
  await page.goto("/portal/account");
  await signIn(page, email);
  await expect(page.getByText("verified", { exact: true })).toBeVisible();
  const mine = api((await (await response).json()).access_token);
  await context.close();
  const orgs: Org[] = [];
  for (const [i, name] of names.entries()) orgs.push(await mine<Org>("POST", "/v1/tenants", { slug: `${who}-${stamp}-${i}`, name: `${name} ${stamp}` }));
  return { email, orgs, api: mine };
}

async function accessible(page: Page) {
  const found = await new AxeBuilder({ page }).analyze();
  expect(found.violations.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(" ")).join(", ")})`)).toEqual([]);
}

const entries = (page: Page) => page.getByRole("list", { name: "Organisations" }).getByRole("link");

test("a new sign-in with two organisations asks once; a reload does not", async ({ browser, fresh }) => {
  const { email, orgs } = await personWith(browser, "two", ["Alpha", "Beta"]);
  const [alpha, beta] = orgs as [Org, Org];
  const page = await fresh();
  await page.goto("/portal/");
  await signIn(page, email);
  await loaded(page, "Organisations");
  await expect(page).toHaveURL(/\/portal\/organisations$/);
  await expect(entries(page)).toHaveCount(2);
  await expect(entries(page).first()).toBeFocused();
  await accessible(page);
  await entries(page).filter({ hasText: beta.name }).click();
  await loaded(page, beta.name);

  await page.goto("/portal/"); // loads the portal afresh within the same sign-in session
  await loaded(page, beta.name);
  await expect(page).toHaveURL(new RegExp(`/portal/t/${beta.id}$`));

  // a new browser is a new sign-in: asked again; a deep link by address name is not interrupted
  const linked = await fresh();
  await linked.goto(`/portal/t/${alpha.slug}/members`);
  await signIn(linked, email);
  await loaded(linked, "Members");
  await expect(linked).toHaveURL(new RegExp(`/portal/t/${alpha.id}/members$`));
  await linked.goto("/portal/");
  await loaded(linked, alpha.name);
  const other = await fresh();
  await other.goto("/portal/");
  await signIn(other, email);
  await loaded(other, "Organisations");
});

test("a link into someone else's organisation says who is signed in", async ({ as }) => {
  const { people } = seed();
  const page = await as("member");
  for (const ref of ["00000000-0000-4000-8000-000000000000", "no-such-organisation"]) {
    await page.goto(`/portal/t/${ref}/members`);
    await expect(page.getByText("Not a member of this organisation")).toBeVisible();
    await expect(page.getByText(`You are signed in as ${people.member.email}`)).toBeVisible();
  }
  await accessible(page);
  await page.getByRole("link", { name: "Choose an organisation" }).click();
  await loaded(page, "Organisations");
  await page.goBack();
  await page.getByRole("button", { name: "Sign in as someone else" }).click();
  await expect(page.locator("#kc-login")).toBeVisible();
});

test("an operator sees Installation first", async ({ browser, fresh }) => {
  const { email } = await personWith(browser, "boss", ["Gamma", "Delta"], true);
  const page = await fresh();
  await page.goto("/portal/");
  await signIn(page, email);
  await loaded(page, "Organisations");
  await expect(entries(page)).toHaveCount(3);
  await expect(entries(page).first()).toContainText("Installation");
  await accessible(page);
});
