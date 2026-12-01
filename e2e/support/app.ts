// SPDX-License-Identifier: Apache-2.0
// An app's sign-in, as far as the tests need it: an authorisation request with PKCE and the code's exchange.
import { createHash, randomBytes } from "node:crypto";
import { expect, type Page, type Request } from "@playwright/test";
import { appApi } from "./api";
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

/**
 * A launchable app for the portal tests ("Tiles": a launch address, two roles, viewer suggested and editor for owners),
 * registered by the operator, enabled by each owner given, with its storage ready in each of those organisations, so
 * that its tile opens. Nothing listens at its address: the tests read the tile, they do not open it.
 */
export const TILES = { slug: "tiles", name: "Tiles" };
type Call = <T = any>(method: string, path: string, body?: unknown) => Promise<T>;
export async function tilesApp(operator: Call, organisations: { api: Call; id: string }[]) {
  const base = "http://localhost:27099";
  await operator("PUT", `/admin/v1/apps/${TILES.slug}`, {
    slug: TILES.slug, name: TILES.name, auth: { redirect_uris: [`${base}/*`], public_client: true },
    permissions: [{ name: "tile.read" }, { name: "tile.write" }],
    roles: [{ name: "viewer", permissions: ["tile.read"] }, { name: "editor", permissions: ["tile.read", "tile.write"] }],
    default_role: "viewer", owner_role: "editor",
    tenancy: { modes: ["shared"], managers: ["app"] },
    launch: { url: `${base}/tiles?tenant={tenant}`, description: "The browser tests' launchable app" },
  });
  const secret = await operator<{ client_id: string; secret: string }>("POST", `/admin/v1/apps/${TILES.slug}/secrets`, { label: "browser tests" });
  const app = appApi(secret.client_id, secret.secret);
  for (const o of organisations) {
    await o.api("PUT", `/v1/tenants/${o.id}/apps/${TILES.slug}`);
    await app("PUT", `/v1/apps/${TILES.slug}/bindings/main`, { tenant: o.id, location_label: "nowhere: the test reads the tile" });
    await app("POST", `/v1/apps/${TILES.slug}/bindings/main:ready`, { tenant: o.id });
  }
}
