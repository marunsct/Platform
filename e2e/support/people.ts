// SPDX-License-Identifier: Apache-2.0
// Extra people and tokens for tests that need more than the seeded organisation.
import type { Browser, Page } from "@playwright/test";
import { api, keycloakAdmin } from "./api";
import { MATURA } from "./env";
import { expect, loaded, signIn } from "./portal";

/** Opens My account on a signed-in page and returns the access token the portal received. */
export async function tokenOf(page: Page): Promise<string> {
  const token = page.waitForResponse((r) => r.url().endsWith("/protocol/openid-connect/token") && r.ok());
  await page.goto("/portal/account");
  await loaded(page, "My account");
  return (await (await token).json()).access_token;
}

/** A new person who has signed in once, so that maturad knows them: their user id. */
export async function holder(browser: Browser, email: string): Promise<string> {
  const kc = await keycloakAdmin();
  await kc.createUser(email, "Holder");
  const context = await browser.newContext({ baseURL: MATURA });
  const page = await context.newPage();
  const token = page.waitForResponse((r) => r.url().endsWith("/protocol/openid-connect/token") && r.ok());
  await page.goto("/portal/account");
  await signIn(page, email);
  await expect(page.getByText("verified", { exact: true })).toBeVisible(); // maturad has made the account
  const { access_token } = await (await token).json();
  const me = await api(access_token)<{ user: { id: string } }>("GET", "/v1/me");
  await context.close();
  return me.user.id;
}
