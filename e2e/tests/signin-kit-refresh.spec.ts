// SPDX-License-Identifier: Apache-2.0
// The kits' sessions across the end of an access token, with the realm's refresh tokens, each of which works once: two
// tabs at a time, and an old copy of the cookie. Run by `scripts/e2e.sh examples`.
import type { BrowserContext, Page } from "@playwright/test";
import { atKeycloak, cast, found, notesOf, RENEWS_AFTER, TOKEN_LIFE, tokenRequest, tokensOf, WEB } from "../support/examples";
import { expect, signIn, test } from "../support/portal";

/** Seconds a kit without a store keeps what a refresh gave, for requests with the cookie from before it (contract §13.4). */
const KEPT = 15;

test("what Keycloak answers to a refresh token that comes twice", async ({ browser, fresh, problems }) => {
  const app = WEB[0]!;
  const { member } = await cast(browser, [app.slug], "reader");
  const page = await fresh();
  const first = await tokensOf(page, problems, app, member.email);
  expect(first.refresh_token, `${first.error}: ${first.error_description}`).toBeTruthy();
  const refresh = (token: string) => tokenRequest({ grant_type: "refresh_token", client_id: app.slug, refresh_token: token });
  const second = await refresh(first.refresh_token!);
  expect(second.refresh_token, `${second.error}: ${second.error_description}`).toBeTruthy();
  const again = await refresh(first.refresh_token!);
  expect(again.error).toBe("invalid_grant");
  found(`Keycloak refuses the second use of a refresh token: ${again.error}: ${again.error_description}`);
  const newest = await refresh(second.refresh_token!);
  found(newest.access_token ? "afterwards the newest refresh token of that sign-in still works"
    : `afterwards the newest refresh token of that sign-in is refused too: ${newest.error}: ${newest.error_description}`);
  const silent = await tokensOf(page, problems, app);
  found(silent.access_token ? "the person is still signed in to Keycloak" : `the person has to sign in to Keycloak again: ${silent.error}`);
});

test("in every kit two tabs renew one session, and an old copy of the cookie does not sign the person out", async ({ browser, fresh }) => {
  test.setTimeout(240_000);
  const { member, north } = await cast(browser, WEB.map((a) => a.slug), "reader");
  const open: { app: (typeof WEB)[0]; page: Page; before: Awaited<ReturnType<BrowserContext["cookies"]>> }[] = [];
  for (const app of WEB) {
    const page = await fresh();
    await page.goto(`${app.url}/notes`);
    await signIn(page, member.email);
    await expect(notesOf(page, north), app.name).toBeVisible();
    const before = (await page.context().cookies(app.url)).filter((c) => c.name.startsWith("matura_"));
    open.push({ app, page, before });
  }

  await open[0]!.page.waitForTimeout((TOKEN_LIFE + 1) * 1000); // now every one of the four tokens has ended
  for (const { app, page } of open) {
    const other = await page.context().newPage();
    const opened = [atKeycloak(page), atKeycloak(other)];
    await Promise.all([page, other].map((tab) => tab.goto(`${app.url}/notes`)));
    for (const tab of [page, other]) await expect(notesOf(tab, north), `${app.name}: a tab after the token's end`).toBeVisible();
    expect(opened.flat(), `${app.name}: the session renews itself`).toEqual([]);
    await other.close();
  }

  await open[0]!.page.waitForTimeout((Math.max(KEPT, RENEWS_AFTER) + 2) * 1000);
  for (const { app, page, before } of open) {
    // another browser with the cookie from before: the app can only send a refresh token that has been used
    const copy = await fresh();
    await copy.context().addCookies(before);
    await copy.goto(`${app.url}/notes`);
    await expect(copy.locator("#kc-login"), `${app.name}: the old cookie signs nobody in`).toBeVisible();
    // the person goes on, and types nothing
    const opened = atKeycloak(page);
    await page.goto(`${app.url}/notes`);
    await expect(notesOf(page, north), `${app.name}: the person's own browser`).toBeVisible();
    found(`${app.name}: after an old cookie was used, the person's session ${opened.length === 0 ? "renewed itself" : "was signed in again by Keycloak, without a form"}`);
  }
});
