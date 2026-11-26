// SPDX-License-Identifier: Apache-2.0
// The test fixture: it fails a test that logs a console error, throws in the page or gets an HTTP error it did not
// say it expects; and it opens the portal as one of the seeded people.
import { test as base, expect, type Browser, type BrowserContext, type Page } from "@playwright/test";
import { readFileSync } from "node:fs";
import { MATURA, PASSWORD } from "./env";

export type Role = "operator" | "owner" | "admin" | "member";

export interface Seed {
  run: string;
  tenant: { id: string; name: string; slug: string };
  people: Record<Role, { email: string; name: string }>;
}

export const AUTH_DIR = new URL("../.auth/", import.meta.url).pathname;
export const stateFile = (role: Role) => `${AUTH_DIR}${role}.json`;
export const seed = (): Seed => JSON.parse(readFileSync(`${AUTH_DIR}seed.json`, "utf8"));

export class Problems {
  private found: { status?: number; url: string; text: string }[] = [];
  private expected: { status: number; url: RegExp }[] = [];
  private known: RegExp[] = [];

  watch(context: BrowserContext) {
    context.on("console", (m) => {
      if (m.type() !== "error") return;
      const status = /status of (\d{3})/.exec(m.text())?.[1];
      this.found.push({ status: status ? Number(status) : undefined, url: m.location().url, text: `console: ${m.text()} (${m.location().url})` });
    });
    context.on("weberror", (e) => {
      const url = e.page()?.url() ?? "";
      this.found.push({ url, text: `page error: ${e.error().stack ?? e.error().message} on ${url}` });
    });
    context.on("response", (r) => {
      if (r.status() >= 400) this.found.push({ status: r.status(), url: r.url(), text: `HTTP ${r.status()}: ${r.request().method()} ${r.url()}` });
    });
  }

  /** An error this test brings about on purpose: the HTTP response and the browser's console line about it. */
  expectHttp(status: number, url: RegExp) {
    this.expected.push({ status, url });
  }

  /** A page error with a known cause outside Matura. */
  expectPageError(message: RegExp) {
    this.known.push(message);
  }

  unexpected(): string[] {
    return this.found
      .filter((f) => !this.expected.some((e) => e.status === f.status && e.url.test(f.url)))
      .filter((f) => !(f.text.startsWith("page error: ") && this.known.some((re) => re.test(f.text))))
      .map((f) => f.text);
  }
}

export const test = base.extend<{ problems: Problems; as: (role: Role) => Promise<Page>; fresh: () => Promise<Page> }>({
  problems: [
    async ({ context }, use) => {
      const problems = new Problems();
      problems.watch(context);
      await use(problems);
      expect(problems.unexpected(), "console errors, page errors and HTTP errors").toEqual([]);
    },
    { auto: true },
  ],
  /** A page signed in as a seeded person (the identity provider's session from the setup). */
  as: async ({ browser, problems }, use) => {
    const open = opener(browser, problems);
    await use((role) => open.page(stateFile(role)));
    await open.close();
  },
  /** A page nobody is signed in to. */
  fresh: async ({ browser, problems }, use) => {
    const open = opener(browser, problems);
    await use(() => open.page());
    await open.close();
  },
});

function opener(browser: Browser, problems: Problems) {
  const contexts: BrowserContext[] = [];
  return {
    async page(storageState?: string) {
      const context = await browser.newContext({ baseURL: MATURA, storageState });
      contexts.push(context);
      problems.watch(context);
      return context.newPage();
    },
    close: () => Promise.all(contexts.map((c) => c.close())),
  };
}

export { expect };

/** Fills in Keycloak's sign-in form. */
export async function signIn(page: Page, email: string, password = PASSWORD) {
  await page.locator("#username").fill(email);
  await page.locator("#password").fill(password);
  await page.locator("#kc-login").click();
}

/** Waits until the page has its heading, nothing is still loading and the network is quiet. */
export async function loaded(page: Page, heading: string) {
  await expect(page.getByRole("heading", { level: 1, name: heading, exact: true })).toBeVisible();
  await page.waitForLoadState("networkidle");
  await expect(page.locator('main [aria-busy="true"], main .animate-pulse, main .animate-spin')).toHaveCount(0);
}

/** Opens a portal address (signing in again silently) and waits for the page. */
export async function visit(page: Page, path: string, heading: string) {
  await page.goto(`/portal${path}`);
  await loaded(page, heading);
}

/** Clicks outside the open dialog, on its backdrop. */
export async function clickBackdrop(page: Page) {
  await page.mouse.click(5, 5);
}
