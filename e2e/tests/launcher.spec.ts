// SPDX-License-Identifier: Apache-2.0
// The launcher (access features §3): the sample app's manifest has a launch address; its tile on an organisation's
// home opens the app in that organisation, without the app's organisation chooser.
import { readFileSync } from "node:fs";
import type { Page } from "@playwright/test";
import { api, appApi, keycloakAdmin } from "../support/api";
import { MATURA, NOTES } from "../support/env";
import { personWith, tokenOf } from "../support/people";
import { LAUNCH } from "../support/launch";
import { expect, signIn, stateFile, test } from "../support/portal";

test.skip(!NOTES, "the sample app is not running (MATURA_E2E_NOTES)");

const title = (page: Page, name: string) => page.getByRole("heading", { level: 1, name: `Notes of ${name}` });

test("a tile opens the app in the organisation the portal shows", async ({ browser, fresh }) => {
  test.setTimeout(120_000);
  await (await keycloakAdmin()).createAppClient("notes", NOTES);
  const context = await browser.newContext({ baseURL: MATURA, storageState: stateFile("operator") });
  const operator = api(await tokenOf(await context.newPage()));
  await context.close();
  // the fixture's addresses are its development port: here the sample answers at NOTES
  const fixture = readFileSync(new URL("../fixtures/notes-manifest.json", import.meta.url), "utf8");
  const manifest = JSON.parse(fixture.replaceAll("http://localhost:7778", NOTES));
  await operator("PUT", "/admin/v1/apps/notes", manifest);
  const person = await personWith(browser, "launcher", ["East", "West"]);
  const [east, west] = person.orgs as [(typeof person.orgs)[0], (typeof person.orgs)[0]];
  for (const org of [east, west]) await person.api("PUT", `/v1/tenants/${org.id}/apps/notes`);
  // the app manages its own storage, and its tile opens only once the app says that storage is ready
  const secret = await operator<{ client_id: string; secret: string }>("POST", "/admin/v1/apps/notes/secrets", { label: "launcher test" });
  const notes = appApi(secret.client_id, secret.secret);
  for (const org of [east, west]) {
    await notes("PUT", "/v1/apps/notes/bindings/main", { tenant: org.id, location_label: "the sample's memory" });
    await notes("POST", "/v1/apps/notes/bindings/main:ready", { tenant: org.id });
  }

  const page = await fresh();
  await page.goto(`${MATURA}/portal/t/${west.id}`);
  await signIn(page, person.email);
  const apps = page.getByRole("list", { name: "Apps" });
  // the tile's address is maturad's launch address, whose ticket works once: the click below spends it
  await expect(apps.getByRole("link", { name: `Open ${manifest.name}` })).toHaveAttribute("href", LAUNCH);
  await apps.getByRole("link", { name: `Open ${manifest.name}` }).click();
  await expect(title(page, west.name)).toBeVisible(); // no chooser in between
  await expect(page.getByRole("heading", { level: 1, name: "Choose an organisation" })).toHaveCount(0);

  await page.goto(`${MATURA}/portal/t/${east.id}`);
  await page.getByRole("list", { name: "Apps" }).getByRole("link", { name: `Open ${manifest.name}` }).click();
  await expect(title(page, east.name)).toBeVisible();
});
