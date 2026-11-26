// SPDX-License-Identifier: Apache-2.0
// The organisation chooser inside Keycloak's sign-in (technical specification §6): a person in thirty organisations
// signs in to an app. Search, keyboard, entries that cannot be chosen, accessibility (axe) and no JavaScript.
import { createHash, randomBytes } from "node:crypto";
import AxeBuilder from "@axe-core/playwright";
import type { Browser, Page, Request } from "@playwright/test";
import { api, keycloakAdmin } from "../support/api";
import { MATURA, REALM } from "../support/env";
import { holder, tokenOf } from "../support/people";
import { expect, seed, signIn, stateFile, test } from "../support/portal";

const APP = "agentcanvas"; // the development realm's app client; seed.setup registers the app
const CALLBACK = "http://localhost:7777/callback"; // nothing listens there: the test answers it itself

interface Org { id: string; slug: string; name: string }

let person: string;
const orgs: Org[] = [];
let suspended: Org;
let withoutApp: Org;
const HOSTILE = `<img src=x onerror=alert(1)> & "Co" \${7*7}`;

async function tokenFrom(browser: Browser, state: string) {
  const context = await browser.newContext({ baseURL: MATURA, storageState: state });
  const token = await tokenOf(await context.newPage());
  await context.close();
  return token;
}

test.beforeAll(async ({ browser }) => {
  test.setTimeout(180_000);
  const { run } = seed();
  person = `many-${run}-${Date.now().toString(36)}@portal.e2e.test`;
  await holder(browser, person);
  const context = await browser.newContext({ baseURL: MATURA });
  const page = await context.newPage();
  const response = page.waitForResponse((r) => r.url().endsWith("/protocol/openid-connect/token") && r.ok());
  await page.goto("/portal/account");
  await signIn(page, person);
  const mine = api((await (await response).json()).access_token);
  await context.close();
  const stamp = Date.now().toString(36).slice(-5);
  for (let i = 1; i <= 30; i++) {
    const n = String(i).padStart(2, "0");
    const name = i === 2 ? HOSTILE : `Company ${n}`;
    const org = await mine<Org>("POST", "/v1/tenants", { slug: `many-${stamp}-${n}`, name });
    orgs.push(org);
    if (i !== 30) await mine("PUT", `/v1/tenants/${org.id}/apps/${APP}`);
  }
  suspended = orgs[28]!;
  withoutApp = orgs[29]!;
  const operator = api(await tokenFrom(browser, stateFile("operator")));
  await operator("POST", `/admin/v1/tenants/${suspended.id}:suspend`, { reason: "browser test" });
});

/** Starts an authorisation request of the app; returns what exchanges the code it ends with. */
async function authorize(page: Page, extra: Record<string, string> = {}) {
  const verifier = randomBytes(32).toString("base64url");
  let code: string | undefined;
  // the redirect back to the app is read from the request: nothing needs to answer it
  const listen = (r: Request) => {
    if (r.url().startsWith(CALLBACK)) code = new URL(r.url()).searchParams.get("code") ?? undefined;
  };
  page.on("request", listen);
  await page
    .goto(`${REALM}/protocol/openid-connect/auth?${new URLSearchParams({
      client_id: APP, response_type: "code", redirect_uri: CALLBACK, scope: "openid", code_challenge_method: "S256",
      code_challenge: createHash("sha256").update(verifier).digest("base64url"), ...extra,
    })}`)
    .catch((e: Error) => {
      if (!code) throw e; // a silent sign-in ends at the app, where nothing listens
    });
  return async () => {
    await expect.poll(() => code, { message: "the app got a code" }).toBeTruthy();
    page.off("request", listen);
    const res = await fetch(`${REALM}/protocol/openid-connect/token`, {
      method: "POST",
      body: new URLSearchParams({ grant_type: "authorization_code", client_id: APP, code: code!, redirect_uri: CALLBACK, code_verifier: verifier }),
    });
    const body = await res.json();
    if (!body.access_token) return { error: `${body.error}: ${body.error_description}`, tenant: undefined };
    return { error: undefined, tenant: JSON.parse(Buffer.from(body.access_token.split(".")[1], "base64url").toString()).tenant as string };
  };
}

const heading = (page: Page) => page.getByRole("heading", { level: 1, name: "Choose an organisation" });
const entries = (page: Page) => page.locator("#matura-organisations li:visible");

async function accessible(page: Page) {
  const found = await new AxeBuilder({ page }).analyze();
  expect(found.violations.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(" ")).join(", ")})`)).toEqual([]);
}

test("many organisations: search, keyboard, unusable entries and no accessibility violation", async ({ fresh }) => {
  const page = await fresh();
  const finish = await authorize(page);
  await signIn(page, person);
  await expect(heading(page)).toBeVisible();
  await expect(page.locator("h1")).toHaveCount(1);
  await expect(page.getByText(`Signed in as ${person}`)).toBeVisible();
  await expect(entries(page)).toHaveCount(30);
  await expect(page.getByRole("status")).toHaveText("Organisations shown: 30");
  // focus starts on a real button: the preselected organisation
  await expect(page.locator("#matura-organisations button[name=tenant]:focus")).toHaveCount(1);
  // a name is text, whatever it holds
  await expect(page.getByRole("button", { name: HOSTILE })).toBeVisible();
  await expect(page.locator("#matura-organisations img")).toHaveCount(0);

  // what cannot be chosen comes last, says why in words and cannot be submitted
  for (const [org, why] of [[suspended, "suspended"], [withoutApp, "this app is not enabled"]] as const) {
    const entry = entries(page).filter({ hasText: org.name });
    await expect(entry.getByRole("button")).toBeDisabled();
    await expect(entry.getByRole("button")).toHaveAccessibleDescription(new RegExp(why));
    await expect(entry.locator("button[name=tenant]")).toHaveCount(0);
  }
  await expect(entries(page).nth(29).getByRole("button")).toBeDisabled();
  await expect(entries(page).nth(28).getByRole("button")).toBeDisabled();
  await accessible(page);
  await page.setViewportSize({ width: 320, height: 640 }); // 200% zoom and beyond: nothing scrolls sideways
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320);

  const search = page.getByRole("searchbox", { name: "Search organisations" });
  await search.fill("no such place");
  await expect(entries(page)).toHaveCount(0);
  await expect(page.getByRole("status")).toHaveText("No organisation matches your search.");
  const wanted = orgs[16]!;
  await search.fill(wanted.slug);
  await expect(entries(page)).toHaveCount(1);
  await expect(page.getByRole("status")).toHaveText("Organisations shown: 1");
  await accessible(page);
  await search.press("Enter"); // moves to the only match, and sends nothing by itself
  await expect(entries(page).getByRole("button")).toBeFocused();
  await expect(heading(page)).toBeVisible();
  await page.keyboard.press("Enter");
  expect(await finish()).toEqual({ error: undefined, tenant: wanted.slug });
});

test("a forged choice of a suspended organisation gets no token", async ({ fresh }) => {
  const page = await fresh();
  await authorize(page);
  await signIn(page, person);
  await expect(heading(page)).toBeVisible();
  // the page submits it anyway: the step asks again
  await entries(page).filter({ hasText: suspended.name }).getByRole("button").evaluate((b: HTMLButtonElement, id) => {
    Object.assign(b, { disabled: false, type: "submit", name: "tenant", value: id });
  }, suspended.id);
  const posted = page.waitForResponse((r) => r.request().method() === "POST" && r.url().includes("/login-actions/required-action"));
  await entries(page).filter({ hasText: suspended.name }).getByRole("button").click();
  await posted;
  await expect(heading(page)).toBeVisible();
  await expect(entries(page).filter({ hasText: suspended.name }).getByRole("button")).toBeDisabled();
  // and past the page, naming it in the request, token-context refuses it
  const second = await fresh();
  const finish = await authorize(second, { matura_tenant: suspended.id });
  await signIn(second, person);
  expect((await finish()).error).toBe("access_denied: tenant_suspended");
});

test("without JavaScript the search is sent to the server and the form still chooses", async ({ browser }) => {
  const context = await browser.newContext({ baseURL: MATURA, javaScriptEnabled: false });
  const page = await context.newPage();
  const finish = await authorize(page);
  await signIn(page, person);
  await expect(heading(page)).toBeVisible();
  await expect(entries(page)).toHaveCount(30);
  const wanted = orgs[4]!;
  await page.getByRole("searchbox", { name: "Search organisations" }).fill(wanted.slug.toUpperCase());
  await page.getByRole("searchbox", { name: "Search organisations" }).press("Enter");
  await expect(entries(page)).toHaveCount(1);
  await expect(page.getByRole("status")).toHaveText("Organisations shown: 1");
  await entries(page).getByRole("button").click();
  expect(await finish()).toEqual({ error: undefined, tenant: wanted.slug });
  await context.close();
});

test("sign in as someone else ends this sign-in, new or silent", async ({ fresh }) => {
  const { people } = seed();
  const page = await fresh();
  const first = await authorize(page);
  await signIn(page, person);
  await page.getByRole("link", { name: "Sign in as someone else" }).click();
  await expect(page.locator("#kc-login")).toBeVisible();
  await signIn(page, person);
  await page.locator("#matura-organisations button[name=tenant]").first().click();
  expect((await first()).error).toBeUndefined();

  // signed in already: the link ends that session, and someone else can sign in
  const finish = await authorize(page, { matura_tenant: "@choose" });
  await expect(heading(page)).toBeVisible();
  await page.getByRole("link", { name: "Sign in as someone else" }).click();
  await expect(page.locator("#kc-login")).toBeVisible();
  await signIn(page, people.owner.email); // one organisation: no page
  expect(await finish()).toEqual({ error: undefined, tenant: seed().tenant.slug });
});
