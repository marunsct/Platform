// SPDX-License-Identifier: Apache-2.0
// Extra people and tokens for tests that need more than the seeded organisation.
import type { Browser, BrowserContext, Page } from "@playwright/test";
import { api, keycloakAdmin } from "./api";
import { MATURA } from "./env";
import { enrolSecondFactor, expect, loaded, seed, signIn, stateFile, type Role } from "./portal";

/** Opens My account on a signed-in page and returns the access token the portal received. */
export async function tokenOf(page: Page): Promise<string> {
  const token = page.waitForResponse((r) => r.url().endsWith("/protocol/openid-connect/token") && r.ok())
    // its body is read at once: once the page navigates on, the browser no longer has it
    .then((r) => r.json() as Promise<{ access_token: string }>);
  await page.goto("/portal/account");
  await loaded(page, "My account");
  return (await token).access_token;
}

/** A new person who has signed in once, so that maturad knows them: their user id. */
export async function holder(browser: Browser, email: string): Promise<string> {
  const kc = await keycloakAdmin();
  await kc.createUser(email, "Holder");
  const context = await browser.newContext({ baseURL: MATURA });
  const page = await context.newPage();
  const token = page.waitForResponse((r) => r.url().endsWith("/protocol/openid-connect/token") && r.ok())
    // its body is read at once: once the page navigates on, the browser no longer has it
    .then((r) => r.json() as Promise<{ access_token: string }>);
  await page.goto("/portal/account");
  await signIn(page, email);
  await expect(page.getByText("verified", { exact: true })).toBeVisible(); // maturad has made the account
  const { access_token } = await token;
  const me = await api(access_token)<{ user: { id: string } }>("GET", "/v1/me");
  await context.close();
  return me.user.id;
}

export interface Org { id: string; slug: string; name: string }

/**
 * A new person (an operator if asked) with organisations of their own, made through the API with their own token.
 * cookies are of the sign-in session: a page given them signs in without the form (an operator's would ask for the
 * one-time code).
 */
export async function personWith(browser: Browser, who: string, names: string[], operator = false) {
  const { run } = seed();
  const stamp = Date.now().toString(36).slice(-5);
  const email = `${who}-${run}-${stamp}@portal.e2e.test`;
  await (await keycloakAdmin()).createUser(email, who, operator);
  const context = await browser.newContext({ baseURL: MATURA });
  const page = await context.newPage();
  const response = page.waitForResponse((r) => r.url().endsWith("/protocol/openid-connect/token") && r.ok())
    // its body is read at once: once the page navigates on, the browser no longer has it
    .then((r) => r.json() as Promise<{ access_token: string }>);
  await page.goto("/portal/account");
  await signIn(page, email);
  if (operator) await enrolSecondFactor(page);
  await expect(page.getByText("verified", { exact: true })).toBeVisible();
  const mine = api((await response).access_token);
  const cookies = await context.cookies();
  await context.close();
  const orgs: Org[] = [];
  for (const [i, name] of names.entries()) orgs.push(await mine<Org>("POST", "/v1/tenants", { slug: `${who}-${stamp}-${i}`, name: `${name} ${stamp}` }));
  return { email, orgs, api: mine, cookies };
}

/** maturad's API as a seeded person, with the token their kept sign-in gets. */
export async function callerAs(browser: Browser, role: Role) {
  const context = await browser.newContext({ baseURL: MATURA, storageState: stateFile(role) });
  const call = api(await tokenOf(await context.newPage()));
  await context.close();
  return call;
}

/** The user id of a member of tenant, found by email. */
export async function memberId(call: ReturnType<typeof api>, tenant: string, email: string): Promise<string> {
  const list = await call<{ items: { user_id: string; email: string }[] }>("GET", `/v1/tenants/${tenant}/members`);
  const m = list.items.find((x) => x.email === email);
  if (!m) throw new Error(`${email} is not a member of ${tenant}`);
  return m.user_id;
}

/** A page signed in as someone personWith made, from their sign-in session's cookies. */
export async function pageOf(browser: Browser, cookies: Awaited<ReturnType<BrowserContext["cookies"]>>, problems?: { watch(c: BrowserContext): Promise<void> }) {
  const context = await browser.newContext({ baseURL: MATURA });
  await context.addCookies(cookies);
  await problems?.watch(context);
  return { page: await context.newPage(), close: () => context.close() };
}
