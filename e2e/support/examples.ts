// SPDX-License-Identifier: Apache-2.0
// The apps of examples/ as `scripts/e2e.sh examples` runs them, and people of their own for each test.
import { createHash, randomBytes } from "node:crypto";
import { appendFileSync } from "node:fs";
import { expect, type Browser, type Page } from "@playwright/test";
import { api, keycloakAdmin } from "./api";
import { KEYCLOAK, MATURA, REALM } from "./env";
import { signIn, type Problems } from "./portal";
import { nextToken } from "./tokens";

const at = (name: string, port: number) => `http://localhost:${process.env[`MATURA_E2E_${name}_PORT`] ?? port}`;

export interface Example { name: string; slug: string; url: string }
export const WEB: Example[] = [
  { name: "FastAPI", slug: "notes", url: at("FASTAPI", 27020) },
  { name: "Go", slug: "notes-go", url: at("GO", 27021) },
  { name: "Next.js", slug: "notes-nextjs", url: at("NEXTJS", 27023) },
  { name: "Express", slug: "notes-express", url: at("EXPRESS", 27024) },
];
export const MCP = { slug: "notes-mcp", url: at("MCP", 27022) };

/** Seconds an access token of the four web apps lives here. A kit renews one with less than 30 seconds left. */
export const TOKEN_LIFE = 40;
/** Seconds after which every kit renews the token at the next request, and then some. */
export const RENEWS_AFTER = TOKEN_LIFE - 30 + 2;

export interface Person { email: string; id: string; api: ReturnType<typeof api> }
export interface Organisation { id: string; slug: string; name: string }

/** Someone new who has signed in to the portal once. `api` is maturad with the token of that session, for five minutes. */
export async function person(browser: Browser, name: string, afterForm?: (page: Page) => Promise<void>, operator = false): Promise<Person & { token: string }> {
  const email = `${name.toLowerCase()}-${randomBytes(4).toString("hex")}@examples.e2e.test`;
  await (await keycloakAdmin()).createUser(email, name, operator);
  const context = await browser.newContext({ baseURL: MATURA });
  const page = await context.newPage();
  const { token } = await nextToken(page);
  await page.goto("/portal/account");
  await signIn(page, email);
  await afterForm?.(page);
  // the first sign-in of a stack that has just started
  await expect(page.getByText("verified", { exact: true })).toBeVisible({ timeout: 30_000 });
  const { access_token } = await token;
  await context.close(); // Keycloak's session goes on
  const call = api(access_token);
  return { email, id: (await call<{ user: { id: string } }>("GET", "/v1/me")).user.id, api: call, token: access_token };
}

/** Two organisations with these apps, their owner, and a member of the first who holds `role` in each app. */
export async function cast(browser: Browser, apps: string[], role: string) {
  const owner = await person(browser, "Wilma");
  const run = randomBytes(3).toString("hex");
  const orgs: Organisation[] = [];
  for (const name of ["North", "South"]) {
    const org = await owner.api<Organisation>("POST", "/v1/tenants", { slug: `${name.toLowerCase()}-${run}`, name: `${name} ${run}` });
    for (const app of apps) await owner.api("PUT", `/v1/tenants/${org.id}/apps/${app}`);
    orgs.push(org);
  }
  const [north, south] = orgs as [Organisation, Organisation];
  const member = await person(browser, "Rex");
  const invitation = await owner.api("POST", `/v1/tenants/${north.id}/invitations`, { email: member.email, tenant_role: "member" });
  await member.api("POST", "/v1/invitations:accept", { token: new URL(invitation.accept_url).searchParams.get("token") });
  let held: { id: string }[] = [];
  /** Gives the member this role in the apps, in place of the one before. */
  const give = async (next: string) => {
    for (const grant of held) await owner.api("DELETE", `/v1/tenants/${north.id}/grants/${grant.id}`);
    held = [];
    for (const app of apps) held.push(await owner.api<{ id: string }>("POST", `/v1/tenants/${north.id}/grants`, { app, user_id: member.id, role: next }));
  };
  await give(role);
  return { owner, member, north, south, give };
}

export const notesOf = (page: Page, org: Organisation) => page.getByRole("heading", { level: 1, name: `Notes of ${org.name}`, exact: true });

/** The addresses of Keycloak that this page's browser opens from now on, without their query. */
export function atKeycloak(page: Page): string[] {
  const opened: string[] = [];
  page.on("request", (r) => {
    if (r.url().startsWith(KEYCLOAK) && r.isNavigationRequest()) opened.push(r.url().split("?")[0]!.slice(KEYCLOAK.length));
  });
  return opened;
}

/**
 * Tokens of a web example that the test holds itself: an authorisation request of the app's client, whose code the app
 * refuses, as it did not start the request, and the test exchanges. `email` signs in on the form; without it, whoever is
 * signed in on this page is. Without tokens, `error` says why.
 */
export async function tokensOf(page: Page, problems: Problems, app: Example, email?: string, organisation?: string) {
  const redirect_uri = `${app.url}/auth/callback`;
  const verifier = randomBytes(48).toString("base64url");
  let answer: URLSearchParams | undefined;
  const listen = (r: { url(): string }) => {
    if (r.url().startsWith(`${redirect_uri}?`)) answer = new URL(r.url()).searchParams;
  };
  page.on("request", listen);
  problems.expectHttp(400, new RegExp(`^${redirect_uri}\\?`));
  problems.expectHttp(404, new RegExp(`^${app.url}/favicon.ico$`)); // a refusal's page may name no icon
  problems.expectConsole(/favicon\.ico/); // which its Content-Security-Policy then refuses
  await page.goto(`${REALM}/protocol/openid-connect/auth?${new URLSearchParams({
    client_id: app.slug, response_type: "code", redirect_uri, scope: "openid", state: "of-the-test", code_challenge_method: "S256",
    code_challenge: createHash("sha256").update(verifier).digest("base64url"), ...(email ? {} : { prompt: "none" }),
    ...(organisation ? { matura_tenant: organisation } : {}),
  })}`);
  if (email) await signIn(page, email);
  await expect.poll(() => answer, { message: "Keycloak returns to the app" }).toBeTruthy();
  page.off("request", listen);
  const code = answer!.get("code");
  if (!code) return { error: answer!.get("error") ?? "no code" };
  return tokenRequest({ grant_type: "authorization_code", client_id: app.slug, code, redirect_uri, code_verifier: verifier });
}

export interface Tokens { access_token?: string; refresh_token?: string; error?: string; error_description?: string }

export async function tokenRequest(form: Record<string, string>): Promise<Tokens> {
  return (await fetch(`${REALM}/protocol/openid-connect/token`, { method: "POST", body: new URLSearchParams(form) })).json() as Promise<Tokens>;
}

/** Keeps a finding: in the test's output and, in CI, in the job's summary. */
export function found(text: string) {
  console.log(`found: ${text}`);
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, `- ${text}\n`);
}
