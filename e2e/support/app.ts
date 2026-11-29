// SPDX-License-Identifier: Apache-2.0
// An app's sign-in, as far as the tests need it: an authorisation request with PKCE and the code's exchange.
import { createHash, randomBytes } from "node:crypto";
import { expect, type Page, type Request } from "@playwright/test";
import { REALM } from "./env";

export const APP = "agentcanvas"; // seed.setup registers the app, which creates its sign-in client
const CALLBACK = "http://localhost:27099/callback"; // nothing may listen there: the test reads the redirect itself

/** Starts an authorisation request of the app; returns what exchanges the code it ends with. */
export async function authorize(page: Page, extra: Record<string, string> = {}) {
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
