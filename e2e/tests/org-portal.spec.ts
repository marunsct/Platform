// SPDX-License-Identifier: Apache-2.0
// An organisation's own page of apps, /portal/o/<name> (docs/review/2026-11-30-portals-roles-linking.md §1.2, acceptance
// checks 3 to 5): members land there with the organisation's branding and no admin navigation; owners and admins land
// on the organisation's home and open it from there; someone who is not a member learns nothing about the name.
import type { Page } from "@playwright/test";
import { TILES, tilesApp } from "../support/app";
import { MATURA } from "../support/env";
import { expectLaunches } from "../support/launch";
import { callerAs, memberId, pageOf, personWith } from "../support/people";
import { expect, loaded, seed, test } from "../support/portal";

// 1×1 images, one blue and one red: enough to tell two logos apart
const BLUE = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==";
const RED = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==";

/** The colour of the line under the portal's top bar, as the browser computed it. */
const accentOf = (page: Page) => page.locator("[data-accent-line]").evaluate((e) => getComputedStyle(e).backgroundColor);
const logoOf = (page: Page) => page.locator("header img").getAttribute("src");

test.describe.configure({ mode: "serial" });

test("a member lands on the organisation's portal: its branding, their apps, no admin navigation", async ({ as, browser }) => {
  test.setTimeout(120_000);
  const { run, tenant, people } = seed();
  const operator = await callerAs(browser, "operator");
  const owner = await callerAs(browser, "owner");
  await tilesApp(operator, [{ api: owner, id: tenant.id }]);
  await owner("PUT", `/v1/tenants/${tenant.id}/portal`, { logo: BLUE, accent: "#2563eb", welcome: `Welcome to ${run}`, support_url: "https://support.example.test/help" });

  // a member without a role in any app: an empty portal, which says whom to ask
  const page = await as("member");
  await page.goto("/portal/");
  await expect(page).toHaveURL(new RegExp(`/portal/o/${tenant.slug}$`));
  await loaded(page, "Your apps");
  await expect(page.getByText("No apps yet")).toBeVisible();
  await expect(page.getByText(`You have no access to an app in ${tenant.name}. Ask one of its admins.`)).toBeVisible();
  await expect(page.getByRole("link", { name: "Contact support" })).toHaveAttribute("href", "https://support.example.test/help");

  // the branding
  await expect(page.getByText(`Welcome to ${run}`)).toBeVisible();
  expect(await logoOf(page)).toBe(BLUE);
  expect(await accentOf(page)).toBe("rgb(37, 99, 235)");
  await expect(page.getByRole("banner")).toContainText(tenant.name);
  // no admin navigation: none of the organisation's admin pages is linked, and no command palette or rail
  for (const name of ["Members", "Invitations", "Role collections", "Settings", "Audit log"]) {
    await expect(page.getByRole("link", { name, exact: true })).toHaveCount(0);
  }
  await expect(page.getByRole("navigation", { name: /organisation/i })).toHaveCount(0);

  // given a role, the member sees the app's tile, with the role under it
  const member = await memberId(owner, tenant.id, people.member.email);
  await owner("POST", `/v1/tenants/${tenant.id}/grants`, { user_id: member, app: TILES.slug, role: "viewer" });
  await page.reload();
  await loaded(page, "Your apps");
  const tile = page.getByRole("list", { name: "Apps" }).getByRole("link", { name: `Open ${TILES.name}` });
  await expectLaunches(page, tile, `http://localhost:27099/tiles?tenant=${tenant.slug}`);
  await expect(tile).toContainText("viewer");
  await expect(tile).toHaveAttribute("rel", "noopener noreferrer");

  // the member menu still reaches the organisation's pages they may read
  await page.getByRole("button", { name: /^Account of / }).click();
  await expect(page.getByRole("menuitem", { name: "Organisation details" })).toBeVisible();
  await expect(page.getByRole("menuitem", { name: "Manage organisation" })).toHaveCount(0);
  await page.keyboard.press("Escape");

  // the short address leads to the same page
  await page.goto(`${MATURA}/o/${tenant.slug}`);
  await expect(page).toHaveURL(new RegExp(`/portal/o/${tenant.slug}$`));
  await loaded(page, "Your apps");
});

test("an admin lands on the organisation's home and opens the portal from there", async ({ as }) => {
  const { tenant } = seed();
  const page = await as("admin");
  await page.goto("/portal/");
  await expect(page).toHaveURL(new RegExp(`/portal/t/${tenant.id}$`));
  await loaded(page, tenant.name);
  await page.getByRole("link", { name: "Open the portal" }).first().click();
  await expect(page).toHaveURL(new RegExp(`/portal/o/${tenant.slug}$`));
  await loaded(page, "Your apps");
  await page.getByRole("button", { name: /^Account of / }).click();
  await expect(page.getByRole("menuitem", { name: "Manage organisation" })).toBeVisible();
});

test("someone who is not a member gets the same answer as for a name that does not exist", async ({ browser, problems }) => {
  test.setTimeout(90_000);
  const { run, tenant } = seed();
  problems.expectHttp(404, /\/v1\/portal\//);
  const stranger = await personWith(browser, "stranger", ["Elsewhere"]);
  const { page, close } = await pageOf(browser, stranger.cookies, problems);
  const said: string[] = [];
  for (const slug of [tenant.slug, `nothing-${run}`]) {
    await page.goto(`/portal/o/${slug}`);
    await expect(page.getByText("Not a member of this organisation", { exact: true })).toBeVisible();
    // the top bar names the product, not the organisation
    await expect(page.getByRole("banner")).not.toContainText(tenant.name);
    said.push((await page.locator("main").innerText()).replace(slug, "<name>"));
    await expect(page.getByText(tenant.name)).toHaveCount(0);
  }
  expect(said[0]).toBe(said[1]);
  await close();
});

test("two organisations show their own logo and colour", async ({ browser, problems }) => {
  test.setTimeout(90_000);
  const person = await personWith(browser, "brands", ["Blue", "Orange"]);
  const [blue, orange] = person.orgs as [(typeof person.orgs)[0], (typeof person.orgs)[0]];
  await person.api("PUT", `/v1/tenants/${blue.id}/portal`, { logo: BLUE, accent: "#2563eb" });
  await person.api("PUT", `/v1/tenants/${orange.id}/portal`, { logo: RED, accent: "#c2410c" });
  const { page, close } = await pageOf(browser, person.cookies, problems);
  for (const [org, logo, colour] of [[blue, BLUE, "rgb(37, 99, 235)"], [orange, RED, "rgb(194, 65, 12)"]] as const) {
    await page.goto(`/portal/o/${org.slug}`);
    await loaded(page, "Your apps");
    await expect(page.getByRole("banner")).toContainText(org.name);
    expect(await logoOf(page)).toBe(logo);
    expect(await accentOf(page)).toBe(colour);
  }
  await close();
});
