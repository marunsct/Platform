// SPDX-License-Identifier: Apache-2.0
// Choosing an organisation in the portal (technical specification §5.3): the page after sign-in, links by address
// name and links into someone else's organisation.
import AxeBuilder from "@axe-core/playwright";
import type { Browser, Page } from "@playwright/test";
import { api, keycloakAdmin } from "../support/api";
import { APP, authorize } from "../support/app";
import { MATURA } from "../support/env";
import { tokenOf } from "../support/people";
import { expect, loaded, seed, signIn, stateFile, test } from "../support/portal";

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

/** No axe violation on the page, or in one part of it. */
async function accessible(page: Page, part?: string) {
  // what is still fading in has no final colours yet
  await page.evaluate(() => Promise.all(document.getAnimations().filter((a) => a.effect?.getComputedTiming().iterations !== Infinity).map((a) => a.finished)));
  const axe = new AxeBuilder({ page });
  const found = await (part ? axe.include(part) : axe).analyze();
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
    await expect(page.getByText("Not a member of this organisation", { exact: true })).toBeVisible();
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

test("the switcher finds one of thirty organisations by typing and keeps the page", async ({ browser, fresh, problems }) => {
  test.setTimeout(120_000);
  const names = Array.from({ length: 30 }, (_, i) => `Many ${String(i + 1).padStart(2, "0")}`);
  const { email, orgs } = await personWith(browser, "many", names);
  const [first, wanted, stopped] = [orgs[0]!, orgs[16]!, orgs[29]!];
  const operator = await browser.newContext({ baseURL: MATURA, storageState: stateFile("operator") });
  await api(await tokenOf(await operator.newPage()))("POST", `/admin/v1/tenants/${stopped.id}:suspend`, { reason: "browser test" });
  await operator.close();

  const page = await fresh();
  await page.goto(`/portal/t/${first.id}/members`);
  await signIn(page, email);
  await loaded(page, "Members");
  const trigger = page.getByRole("navigation", { name: "Main" }).getByRole("button", { name: new RegExp(first.name) });
  await trigger.click();
  const popup = page.getByRole("dialog", { name: "Switch organisation" });
  const box = popup.getByRole("combobox", { name: "Search organisations" });
  await expect(box).toBeFocused();
  await expect(popup.getByRole("option")).toHaveCount(30);
  await expect(popup.getByRole("option").filter({ hasText: stopped.name })).toContainText("suspended");
  await accessible(page, "nav[aria-label=Main]");
  await box.press("End");
  await expect(popup.getByRole("option").last()).toHaveAttribute("aria-selected", "true");
  await expect(popup.getByRole("option").last()).toBeInViewport();
  await box.press("Escape");
  await expect(popup).toHaveCount(0);
  await expect(trigger).toBeFocused();

  await page.keyboard.press("Enter");
  await box.fill(wanted.slug);
  await expect(popup.getByRole("option")).toHaveCount(1);
  await accessible(page, "nav[aria-label=Main]");
  await box.press("Enter");
  await expect(popup).toHaveCount(0);
  await loaded(page, "Members");
  await expect(page).toHaveURL(new RegExp(`/portal/t/${wanted.id}/members$`));

  await page.getByRole("navigation", { name: "Main" }).getByRole("button", { name: new RegExp(wanted.name) }).click();
  await popup.getByRole("link", { name: "All organisations" }).click();
  await loaded(page, "Organisations");
  await page.getByRole("searchbox", { name: "Search organisations" }).fill(stopped.slug);
  await expect(entries(page)).toHaveCount(1);
  await expect(entries(page)).toContainText("suspended");
  await accessible(page);
  // a suspended organisation can be opened: it says so
  problems.expectHttp(403, /\/v1\/tenants\//);
  await entries(page).click();
  await expect(page.getByText(/this organisation is suspended/i).first()).toBeVisible();
});

test("after accepting an invitation: open the organisation, and the next app sign-in preselects it", async ({ browser, fresh }) => {
  const { run, tenant } = seed();
  // the invited person has an organisation of their own, with the app, which they used last
  const own = await personWith(browser, "joiner", ["Own"]);
  await own.api("PUT", `/v1/tenants/${own.orgs[0]!.id}/apps/${APP}`);
  const before = await fresh();
  const used = await authorize(before);
  await signIn(before, own.email);
  expect((await used()).tenant).toBe(own.orgs[0]!.slug);

  const owner = await browser.newContext({ baseURL: MATURA, storageState: stateFile("owner") });
  const invitation = await api(await tokenOf(await owner.newPage()))<{ accept_url: string }>(
    "POST", `/v1/tenants/${tenant.id}/invitations`, { email: own.email });
  await owner.close();
  const page = await fresh();
  await page.goto(invitation.accept_url);
  await page.locator("#signin").click();
  await signIn(page, own.email);
  await expect(page.getByText("You're in")).toBeVisible({ timeout: 20_000 });
  const open = page.getByRole("link", { name: `Open ${tenant.name}` });
  await accessible(page);
  await open.click();
  await loaded(page, tenant.name);
  await expect(page).toHaveURL(new RegExp(`/portal/t/${tenant.id}$`));

  const app = await fresh();
  const finish = await authorize(app);
  await signIn(app, own.email);
  await expect(app.getByRole("heading", { level: 1, name: "Choose an organisation" })).toBeVisible();
  const preselected = app.locator("#matura-organisations button[name=tenant]:focus");
  await expect(preselected).toContainText(`Portal ${run}`);
  await app.keyboard.press("Enter");
  expect(await finish()).toEqual({ error: undefined, tenant: tenant.slug });
});
