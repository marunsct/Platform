// SPDX-License-Identifier: Apache-2.0
// The address of an app's tile: maturad's launch address with a signed ticket, which records the organisation for the
// sign-in and sends the browser on to the app (docs/review/2026-12-03-launch-with-organisation.md).
import { expect, type Locator, type Page } from "@playwright/test";
import { MATURA } from "./env";

export const LAUNCH = new RegExp(`^${MATURA.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}/v1/launch\\?t=[\\w.-]+$`);

/** The tile holds a launch address, and that address leads to `target`. Spends the tile's ticket. */
export async function expectLaunches(page: Page, tile: Locator, target: string) {
  await expect(tile).toHaveAttribute("href", LAUNCH);
  const answer = await page.request.get((await tile.getAttribute("href"))!, { maxRedirects: 0 });
  expect(answer.status()).toBe(303);
  expect(answer.headers()["location"]).toBe(target);
}
