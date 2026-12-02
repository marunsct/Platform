// SPDX-License-Identifier: Apache-2.0
// The test fixture: it fails a test that logs a console error, throws in the page, breaks the Content-Security-Policy
// or gets an HTTP error it did not say it expects; and it opens the portal as one of the seeded people.
import { createHmac } from "node:crypto";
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
  private consoleKnown: RegExp[] = [];

  /** Starts watching a context. Wait for it before opening the context's first page. */
  async watch(context: BrowserContext) {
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
    // the browser's own console line about a violation does not always say which directive refused what
    await context.addInitScript(() => {
      document.addEventListener("securitypolicyviolation", (e) => {
        console.error(
          `Content-Security-Policy violation of "${e.effectiveDirective}": ${e.blockedURI || "inline"} refused` +
            (e.sourceFile ? ` (${e.sourceFile}:${e.lineNumber})` : ""),
        );
      });
    });
  }

  /** An error this test brings about on purpose: the HTTP response and the browser's console line about it. */
  expectHttp(status: number, url: RegExp) {
    this.expected.push({ status, url });
  }

  /** A console error with a known cause outside Matura, such as a refusal the browser may not read (CORS). */
  expectConsole(message: RegExp) {
    this.consoleKnown.push(message);
  }

  /** A page error with a known cause outside Matura. */
  expectPageError(message: RegExp) {
    this.known.push(message);
  }

  unexpected(): string[] {
    return this.found
      .filter((f) => !this.expected.some((e) => e.status === f.status && e.url.test(f.url)))
      .filter((f) => !(f.text.startsWith("page error: ") && this.known.some((re) => re.test(f.text))))
      .filter((f) => !(f.text.startsWith("console: ") && this.consoleKnown.some((re) => re.test(f.text))))
      .map((f) => f.text);
  }
}

export const test = base.extend<{ problems: Problems; as: (role: Role) => Promise<Page>; fresh: () => Promise<Page> }>({
  problems: [
    async ({ context }, use) => {
      const problems = new Problems();
      await problems.watch(context);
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
      await problems.watch(context);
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

/** The one-time code of a secret as Keycloak's enrolment page gives it (RFC 6238). */
function totp(secret: string): string {
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30_000)));
  const h = createHmac("sha1", Buffer.from(secret)).update(counter).digest();
  return String((h.readUInt32BE(h[19]! & 15) & 0x7fffffff) % 1_000_000).padStart(6, "0");
}

/**
 * Sets up a one-time code on Keycloak's pages and saves the recovery codes: what an operator without a second factor
 * is asked for during the sign-in.
 */
export async function enrolSecondFactor(page: Page) {
  const secret = await page.locator("input[name=totpSecret]").inputValue();
  await page.locator("input[name=totp]").fill(totp(secret));
  await page.locator("input[name=userLabel]").fill("browser test");
  await page.locator("#saveTOTPBtn").click();
  await page.locator("#kcRecoveryCodesConfirmationCheck").check(); // enables the button
  await page.locator("#saveRecoveryAuthnCodesBtn").click();
}

/** Waits until the page has its heading, nothing is still loading and the network is quiet. */
export async function loaded(page: Page, heading: string) {
  await expect(page.getByRole("heading", { level: 1, name: heading, exact: true })).toBeVisible();
  await page.waitForLoadState("networkidle");
  await expect(page.locator(LOADING)).toHaveCount(0);
}

/** What a page that is still loading shows: every loading state of the portal uses one of these. */
export const LOADING = 'main [aria-busy="true"], main .animate-pulse, main .animate-spin';

/** Waits until what is entering or leaving has finished moving: until then colours are not final. */
export async function animationsDone(page: Page) {
  await page.evaluate(() =>
    Promise.all(
      document
        .getAnimations()
        .filter((a) => a.effect?.getComputedTiming().iterations !== Infinity)
        .map((a) => a.finished.catch(() => undefined)), // one that is cancelled is over as well
    ),
  );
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
