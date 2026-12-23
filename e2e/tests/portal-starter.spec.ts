// SPDX-License-Identifier: Apache-2.0
// An organisation's own portal (docs/review/2026-11-30-portals-roles-linking.md §1.3, acceptance checks 7, 9 and 10):
// the starter of sdk/portal-starter, served by this test on a port of its own and connected as a browser portal,
// signs a member in through Keycloak and lists their apps from the Portal API; someone who is not a member gets no
// token. Whether Keycloak lets the page read why it refused (CORS on the token endpoint's error) is recorded as an
// annotation, since the starter handles both.
import { readFileSync } from "node:fs";
import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { TILES, tilesApp } from "../support/app";
import { KEYCLOAK, MATURA } from "../support/env";
import { expectLaunches } from "../support/launch";
import { callerAs, pageOf, personWith } from "../support/people";
import { expect, test } from "../support/portal";

const STARTER = new URL("../../sdk/portal-starter/", import.meta.url);
const PORT = Number(process.env.MATURA_E2E_STARTER_PORT ?? Number(new URL(MATURA).port) + 13);
const ORIGIN = `http://localhost:${PORT}`;

let server: Server | undefined;
test.afterAll(() => new Promise<void>((done) => (server ? server.close(() => done()) : done())));

/** Serves the starter with the connection's values in its <meta> elements and this stack's origins in its policy. */
async function serve(values: { api: string; issuer: string; organisation: string; clientId: string }) {
  const index = readFileSync(new URL("index.html", STARTER), "utf8")
    .replace("connect-src http://localhost:6001 http://localhost:6002", `connect-src ${new URL(MATURA).origin} ${new URL(KEYCLOAK).origin}`)
    .replace(/(<meta name="matura-api" content=")[^"]*/, `$1${values.api}`)
    .replace(/(<meta name="matura-issuer" content=")[^"]*/, `$1${values.issuer}`)
    .replace(/(<meta name="matura-organisation" content=")[^"]*/, `$1${values.organisation}`)
    .replace(/(<meta name="matura-client-id" content=")[^"]*/, `$1${values.clientId}`);
  const files: Record<string, [string, string]> = {
    "/": ["text/html; charset=utf-8", index],
    "/portal.js": ["text/javascript; charset=utf-8", readFileSync(new URL("portal.js", STARTER), "utf8")],
    "/portal.css": ["text/css; charset=utf-8", readFileSync(new URL("portal.css", STARTER), "utf8")],
  };
  server = createServer((req, res) => {
    const file = files[new URL(req.url ?? "/", ORIGIN).pathname];
    if (!file) return void res.writeHead(404).end();
    res.writeHead(200, { "Content-Type": file[0], "Cache-Control": "no-store" }).end(file[1]);
  });
  await new Promise<void>((done) => server!.listen(PORT, "127.0.0.1", done));
  expect((server.address() as AddressInfo).port).toBe(PORT);
}

test("the starter, connected as an organisation's own portal, signs a member in and lists their apps; a non-member gets no token", async ({ browser, problems }) => {
  test.setTimeout(180_000);
  const owner = await personWith(browser, "starter", ["Starter"]);
  const org = owner.orgs[0]!;
  await tilesApp(await callerAs(browser, "operator"), [{ api: owner.api, id: org.id }]);
  const portal = await owner.api<{ connection?: { client_id: string; issuer: string; api_url: string; organisation: string } }>(
    "PUT", `/v1/tenants/${org.id}/portal`,
    { mode: "external", external_url: `${ORIGIN}/`, redirect_uris: [`${ORIGIN}/`], post_logout_redirect_uris: [`${ORIGIN}/`], client: "public" },
  );
  const c = portal.connection!;
  expect(c.client_id).toBe(`matura-portal-${org.id}`);
  await serve({ api: c.api_url, issuer: c.issuer, organisation: c.organisation, clientId: c.client_id });

  // a member (the owner): Sign in, Keycloak's session answers at once, and the apps are listed
  const member = await pageOf(browser, owner.cookies, problems);
  await member.page.goto(`${ORIGIN}/`);
  await expect(member.page.locator("#status")).toHaveText("Sign in to open your apps.");
  await member.page.getByRole("button", { name: "Sign in" }).click();
  await expect(member.page.locator("#name")).toHaveText(org.name, { timeout: 30_000 });
  await expect(member.page.locator("#apps")).toContainText(TILES.name);
  await expectLaunches(member.page, member.page.locator("#apps a"), `http://localhost:27099/tiles?tenant=${org.slug}`);
  await member.close();

  // someone who is not a member: Keycloak makes no token for this portal's client
  problems.expectHttp(400, /\/protocol\/openid-connect\/token/);
  problems.expectConsole(/blocked by CORS policy|Failed to fetch|net::ERR_FAILED/);
  const outsider = await personWith(browser, "outsider", []);
  const other = await pageOf(browser, outsider.cookies, problems);
  // the browser may get no readable answer at all: then Playwright sees a failed request rather than a response
  const seen: { status?: number; cors?: string; failed?: string }[] = [];
  other.page.on("response", (r) => {
    if (r.url().includes("/protocol/openid-connect/token")) seen.push({ status: r.status(), cors: r.headers()["access-control-allow-origin"] ?? "" });
  });
  other.page.on("requestfailed", (r) => {
    if (r.url().includes("/protocol/openid-connect/token")) seen.push({ failed: r.failure()?.errorText ?? "failed" });
  });
  await other.page.goto(`${ORIGIN}/`);
  await other.page.getByRole("button", { name: "Sign in" }).click();
  await expect(other.page.locator("#status")).toHaveText(/not a member of this organisation/, { timeout: 30_000 });
  expect(seen.length, "the code was taken to the token endpoint").toBeGreaterThan(0);
  expect(seen.some((x) => x.status === 200), "no token was made for someone who is not a member").toBe(false);
  const readable = seen.some((x) => !!x.cors);
  test.info().annotations.push({ type: "keycloak-cors-on-refusal", description: readable ? `the refusal names the origin: ${JSON.stringify(seen)}` : `none: the page cannot read the refusal (${JSON.stringify(seen)})` });
  if (readable) await expect(other.page.locator("#status")).toHaveText("You are not a member of this organisation.");
  await expect(other.page.locator("#apps li")).toHaveCount(0);
  await other.close();
});
