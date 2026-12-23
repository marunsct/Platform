// SPDX-License-Identifier: Apache-2.0
import type { Page } from "@playwright/test";

/**
 * The next answer of Keycloak's token endpoint to this page. It is read on its way to the page, not from the browser
 * afterwards: a page that navigates on takes the bodies of its earlier responses with it. Await the call before the
 * navigation that signs in, and `token` after it.
 */
export async function nextToken(page: Page): Promise<{ token: Promise<{ access_token: string }> }> {
  let found!: (body: { access_token: string }) => void;
  let failed!: (err: Error) => void;
  const token = new Promise<{ access_token: string }>((resolve, reject) => ([found, failed] = [resolve, reject]));
  token.catch(() => {}); // the test may fail before it awaits the token
  await page.route(
    /\/protocol\/openid-connect\/token$/,
    async (route) => {
      const response = await route.fetch();
      const body = await response.text();
      await route.fulfill({ response, body });
      if (response.ok()) found(JSON.parse(body) as { access_token: string });
      else failed(new Error(`the token endpoint answered ${response.status()}: ${body}`));
    },
    { times: 1 },
  );
  return { token };
}
