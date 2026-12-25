// SPDX-License-Identifier: Apache-2.0
// The stack offers English and Japanese (scripts/e2e.sh): a browser that asks for Japanese gets it on Keycloak's pages,
// Matura's and the portal's, and every other browser sees English.
import AxeBuilder from "@axe-core/playwright";
import type { Page } from "@playwright/test";
import { APP, authorize } from "../support/app";
import { MATURA } from "../support/env";
import { personWith } from "../support/people";
import { expect, signIn, test } from "../support/portal";

const language = (page: Page) => page.locator("html").getAttribute("lang");
async function accessible(page: Page) {
  const found = await new AxeBuilder({ page }).analyze();
  expect(found.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`)).toEqual([]);
}

test("in a Japanese browser: sign-in, the chooser, the portal, and the way to English and back", async ({ browser }) => {
  test.setTimeout(120_000);
  const { email, orgs, api } = await personWith(browser, "nihongo", ["Sakura", "Fuji"]);
  for (const o of orgs) await api("PUT", `/v1/tenants/${o.id}/apps/${APP}`); // the chooser offers those with the app
  const context = await browser.newContext({ baseURL: MATURA, locale: "ja-JP" });
  const page = await context.newPage();

  await page.goto("/portal/account");
  await expect(page.locator("#kc-login")).toBeVisible();
  expect(new URL(page.url()).searchParams.get("ui_locales")).toBe("ja");
  expect(await language(page)).toBe("ja");
  await expect(page.locator("#kc-page-title")).toHaveText("アカウントにサインイン");
  await accessible(page);
  await signIn(page, email, "not the password");
  await expect(page.getByText("無効なユーザー名またはパスワードです。").first()).toBeVisible();
  await signIn(page, email);

  await expect(page.getByRole("heading", { level: 1, name: "アカウント", exact: true })).toBeVisible();
  expect(await language(page)).toBe("ja");
  await expect(page.getByRole("navigation", { name: "メイン" }).getByRole("link", { name: "メンバー" })).toBeVisible();

  // an app's sign-in names no language: the browser's own decides
  await authorize(page, { matura_tenant: "@choose" });
  await expect(page.getByRole("heading", { level: 1, name: "組織を選択" })).toBeVisible();
  expect(await language(page)).toBe("ja");
  await expect(page.getByText(`${email}としてサインインしています`)).toBeVisible();
  await accessible(page);

  await page.goto("/portal/account");
  await page.getByLabel("言語").selectOption("en");
  await expect(page.getByRole("heading", { level: 1, name: "My account" })).toBeVisible();
  expect(await language(page)).toBe("en");
  await page.getByRole("button", { name: new RegExp(email) }).click();
  await page.getByRole("menuitem", { name: "Sign out" }).click();
  await expect(page.locator("#kc-login")).toBeVisible();
  await page.goto("/portal/account");
  await expect(page.locator("#kc-page-title")).toHaveText("Sign in to your account"); // the choice, not the browser
  await signIn(page, email);
  await page.getByLabel("Language").selectOption("ja");
  await expect(page.getByRole("heading", { level: 1, name: "アカウント", exact: true })).toBeVisible();
  await context.close();
});

test("the invitation page follows the browser", async ({ browser }) => {
  for (const [locale, title] of [["ja-JP", "招待が見つかりません"], ["en-GB", "No invitation here"], ["fr-FR", "No invitation here"]] as const) {
    const context = await browser.newContext({ baseURL: MATURA, locale });
    const page = await context.newPage();
    await page.goto("/invitations/accept");
    await expect(page.getByRole("heading", { level: 1, name: title })).toBeVisible();
    await context.close();
  }
});

test("a browser that asks for no Japanese sees English everywhere", async ({ fresh }) => {
  const page = await fresh();
  await page.goto("/portal/account");
  await expect(page.locator("#kc-page-title")).toHaveText("Sign in to your account");
  expect(await language(page)).toBe("en");
});
