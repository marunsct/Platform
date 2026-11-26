// SPDX-License-Identifier: Apache-2.0
// The sample app (e2e/fixtures/notes_web.py) with the real Keycloak and maturad: the choice at sign-in, "Switch
// organisation" through @choose, a link by address name, and a switcher of its own that reads the person's
// organisations with the app's token and switches by refreshing (app guide §9).
import { readFileSync } from "node:fs";
import type { Page } from "@playwright/test";
import { api, keycloakAdmin } from "../support/api";
import { MATURA, NOTES } from "../support/env";
import { personWith, tokenOf } from "../support/people";
import { expect, signIn, stateFile, test } from "../support/portal";

test.skip(!NOTES, "the sample app is not running (MATURA_E2E_NOTES)");

const title = (page: Page, name: string) => page.getByRole("heading", { level: 1, name: `Notes of ${name}` });
const chooser = (page: Page) => page.getByRole("heading", { level: 1, name: "Choose an organisation" });

test("the app switches organisation by the chooser, by a link and by itself", async ({ browser, fresh }) => {
  test.setTimeout(120_000);
  await (await keycloakAdmin()).createAppClient("notes", NOTES);
  const context = await browser.newContext({ baseURL: MATURA, storageState: stateFile("operator") });
  const operator = api(await tokenOf(await context.newPage()));
  await context.close();
  await operator("PUT", "/admin/v1/apps/notes", JSON.parse(readFileSync(new URL("../fixtures/notes-manifest.json", import.meta.url), "utf8")));
  const person = await personWith(browser, "notes", ["North", "South", "Empty"]);
  const [north, south, empty] = person.orgs as [(typeof person.orgs)[0], (typeof person.orgs)[0], (typeof person.orgs)[0]];
  for (const org of [north, south]) await person.api("PUT", `/v1/tenants/${org.id}/apps/notes`);

  const page = await fresh();
  await page.goto(`${NOTES}/`);
  await signIn(page, person.email);
  await expect(chooser(page)).toBeVisible(); // the app named no organisation
  await page.getByRole("button", { name: north.name }).click();
  await expect(title(page, north.name)).toBeVisible();
  await expect(page).toHaveURL(`${NOTES}/t/${north.slug}`);

  // the list came from Matura with the app's own token: it says where the app is not enabled
  const list = page.getByRole("list", { name: "Organisations" }).getByRole("listitem");
  await expect(list).toHaveCount(3);
  await expect(list.filter({ hasText: empty.name })).toContainText("app_not_enabled");

  await page.getByRole("link", { name: "Switch organisation" }).click();
  await expect(chooser(page)).toBeVisible();
  await page.getByRole("button", { name: south.name }).click();
  await expect(title(page, south.name)).toBeVisible();

  // a link by address name: signed in already, so no page in between
  await page.goto(`${NOTES}/t/${north.slug}`);
  await expect(title(page, north.name)).toBeVisible();
  await expect(page).toHaveURL(`${NOTES}/t/${north.slug}`);

  // the app's own switcher: one refresh, no redirect to Keycloak
  const visited: string[] = [];
  page.on("request", (r) => visited.push(r.url()));
  await page.getByRole("button", { name: `Switch to ${south.name}` }).click();
  await expect(title(page, south.name)).toBeVisible();
  expect(visited.filter((u) => u.includes("/protocol/openid-connect/auth"))).toEqual([]);

  // a link to an organisation without the app is refused, and offers another
  await page.goto(`${NOTES}/t/${empty.slug}`);
  await expect(page.getByRole("alert")).toHaveText("Matura refused: app_not_enabled");
  await page.getByRole("link", { name: "Switch organisation" }).click();
  await expect(chooser(page)).toBeVisible();

  // the same with oidc-client-ts in a browser: a first sign-in, the chooser, then a switch by refresh
  const spa = await fresh();
  await spa.goto(`${NOTES}/spa`);
  await signIn(spa, person.email);
  await expect(chooser(spa)).toBeVisible();
  await spa.getByRole("button", { name: north.name }).click();
  await expect(title(spa, north.name)).toBeVisible();
  const spaList = spa.getByRole("list", { name: "Organisations" }).getByRole("listitem");
  await expect(spaList.filter({ hasText: empty.name })).toContainText("app_not_enabled");

  const requests: string[] = [];
  spa.on("request", (r) => requests.push(r.url()));
  await spa.getByRole("button", { name: `Switch to ${south.name}` }).click();
  await expect(title(spa, south.name)).toBeVisible();
  expect(requests.filter((u) => u.includes("/protocol/openid-connect/auth"))).toEqual([]);

  await spa.getByRole("button", { name: "Switch organisation" }).click();
  await expect(chooser(spa)).toBeVisible();
  await spa.getByRole("button", { name: north.name }).click();
  await expect(title(spa, north.name)).toBeVisible();
});
