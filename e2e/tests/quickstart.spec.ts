// SPDX-License-Identifier: Apache-2.0
// The quick start (deploy/compose/quickstart.yaml): the three people of the table that `make quickstart` prints sign in
// with their passwords, on a stack nobody has touched. Run by `scripts/e2e.sh quickstart`.
import type { Page } from "@playwright/test";
import { MAILPIT, NOTES } from "../support/env";
import { expect, loaded, signIn, test } from "../support/portal";

const notes = (page: Page) => page.getByRole("heading", { level: 1, name: "Notes of Acme" });

test("Olga is the operator, without a second factor", async ({ fresh }) => {
  const page = await fresh();
  await page.goto("/portal/");
  await signIn(page, "olga@quickstart.test", "quickstart-olga-1");
  await loaded(page, "Dashboard");
  await expect(page).toHaveURL(/\/portal\/operator\/?$/);
  await expect(page.getByRole("row", { name: /notes/i })).toBeVisible();
});

test("Ana owns Acme, which has Notes enabled for everyone", async ({ fresh }) => {
  const page = await fresh();
  await page.goto("/portal/");
  await signIn(page, "ana@quickstart.test", "quickstart-ana-1");
  await loaded(page, "Acme");
  await page.getByRole("navigation", { name: "Main" }).getByRole("link", { name: "App access" }).click();
  await loaded(page, "App access");
  await expect(page.getByRole("region", { name: "Notes", exact: true }).getByRole("link", { name: "everyone who joins gets reader" })).toBeVisible();
});

test("Ben reads his notes in the sample app, and signs out of it", async ({ fresh }) => {
  const page = await fresh();
  await page.goto(NOTES);
  await page.getByRole("link", { name: "Sign in" }).click();
  await signIn(page, "ben@quickstart.test", "quickstart-ben-1");
  await expect(notes(page)).toBeVisible();
  await expect(page).toHaveURL(`${NOTES}/notes`);
  await expect(page.getByText("Signed in as ben@quickstart.test")).toBeVisible();
  await expect(page.getByText("Your role lets you read notes.")).toBeVisible();
  expect(await page.evaluate(() => document.cookie)).not.toContain("notes_"); // no script reads the session

  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(page).toHaveURL(`${NOTES}/`);
  await page.goto(`${NOTES}/notes`); // Matura's session has ended too: the form again
  await expect(page.locator("#kc-login")).toBeVisible();
});

test("Ana, who holds the owner's role, writes a note", async ({ fresh }) => {
  const page = await fresh();
  await page.goto(`${NOTES}/notes`);
  await signIn(page, "ana@quickstart.test", "quickstart-ana-1");
  await expect(notes(page)).toBeVisible();
  await page.getByLabel("New note").fill("Plan the launch");
  await page.getByRole("button", { name: "Add" }).click();
  await expect(page.getByRole("list", { name: "Notes" })).toContainText("Plan the launch");
});

test("the mailbox answers", async ({ request }) => {
  expect((await request.get(MAILPIT)).ok()).toBe(true);
});
