// SPDX-License-Identifier: Apache-2.0
// Every app of examples/ against the real Keycloak and maturad: sign-in, the session's cookie, permissions, switching,
// a second factor and sign-out in each web app, and the MCP server with its agent. Run by `scripts/e2e.sh examples`.
import { spawnSync } from "node:child_process";
import type { Page } from "@playwright/test";
import { keycloakAdmin } from "../support/api";
import { MATURA, REALM } from "../support/env";
import { atKeycloak, cast, MCP, notesOf, RENEWS_AFTER, tokensOf, WEB, type Example, type Organisation } from "../support/examples";
import { enrolSecondFactor, expect, signIn, test } from "../support/portal";

const form = (page: Page) => page.locator("#kc-login");
const list = (page: Page) => page.getByRole("list", { name: "Notes" });

async function add(page: Page, text: string) {
  await page.getByLabel("New note").fill(text);
  await page.getByRole("button", { name: "Add", exact: true }).click();
}

async function switchTo(page: Page, app: Example, org: Organisation) {
  if (app.slug !== "notes-nextjs") return page.getByRole("button", { name: `Switch to ${org.name}` }).click();
  await page.locator(".matura-organisation-switcher select[name=organisation]").selectOption(org.slug);
  await page.getByRole("button", { name: "Switch organisation" }).click();
}

async function signOut(page: Page, app: Example) {
  if (app.slug === "notes-nextjs") await page.locator("details.matura-user-menu > summary").click();
  await page.getByRole("button", { name: "Sign out" }).click();
}

test("the realm says that its answers name it", async () => {
  const discovery = await (await fetch(`${REALM}/.well-known/openid-configuration`)).json();
  expect(discovery).toMatchObject({ issuer: REALM, authorization_response_iss_parameter_supported: true });
});

for (const app of WEB) {
  test(`${app.name}: an owner signs in, writes, switches organisation and deletes with a second factor`, async ({ browser, fresh }) => {
    test.setTimeout(120_000);
    const { owner, north, south } = await cast(browser, [app.slug], "reader");
    const page = await fresh();
    const answers: URLSearchParams[] = [];
    page.on("request", (r) => {
      if (r.url().startsWith(`${app.url}/auth/callback?`)) answers.push(new URL(r.url()).searchParams);
    });
    // as the portal's tile does: the organisation is named, so nobody asks which
    await page.goto(`${app.url}/auth/sign-in?organisation=${north.slug}&return_to=/notes`);
    await signIn(page, owner.email);
    await expect(notesOf(page, north)).toBeVisible();
    await expect(page).toHaveURL(`${app.url}/notes`);
    await expect(page.getByRole("main").getByText(`Signed in as ${owner.email}`)).toBeVisible();
    expect(answers.map((a) => a.get("iss")), "the answer names the realm").toEqual([REALM]);

    const own = (await page.context().cookies(app.url)).filter((c) => c.name.startsWith(`matura_${new URL(app.url).port}`));
    expect(own.length, "the session's cookie").toBeGreaterThan(0);
    for (const c of own) expect(c, c.name).toMatchObject({ httpOnly: true, sameSite: "Lax", path: "/" });
    expect(await page.evaluate(() => document.cookie)).not.toContain("matura_");
    expect(await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))).not.toContain("eyJ");

    await add(page, "Plan the launch");
    await expect(list(page)).toContainText("Plan the launch");
    const opened = atKeycloak(page);
    await switchTo(page, app, south);
    await expect(notesOf(page, south)).toBeVisible();
    await expect(list(page)).toHaveText("No notes yet.");
    await switchTo(page, app, north);
    await expect(notesOf(page, north)).toBeVisible();
    await expect(list(page)).toContainText("Plan the launch");
    expect(opened, "switching stays in the app").toEqual([]);

    await page.getByRole("link", { name: "Delete all notes" }).click();
    await enrolSecondFactor(page); // Keycloak asks for no password again
    await expect(page.getByRole("heading", { level: 1, name: "Delete all notes" })).toBeVisible();
    await expect(page).toHaveURL(`${app.url}/admin`);
    await page.getByRole("button", { name: "Delete all notes" }).click();
    await expect(notesOf(page, north)).toBeVisible();
    await expect(list(page)).toHaveText("No notes yet.");
  });

  test(`${app.name}: a role that is taken away ends with the next token, and signing out ends the session everywhere`, async ({ browser, fresh, problems }) => {
    test.setTimeout(120_000);
    const { member, north, give } = await cast(browser, [app.slug], "admin");
    const page = await fresh();
    await page.goto(`${app.url}/notes`);
    await signIn(page, member.email);
    await expect(notesOf(page, north)).toBeVisible();
    await add(page, "As an admin");
    await expect(list(page)).toContainText("As an admin");

    await give("reader");
    await page.waitForTimeout(RENEWS_AFTER * 1000);
    // the page still has its form: the app asks the new token
    const nextjs = app.slug === "notes-nextjs"; // a server action that throws
    problems.expectHttp(nextjs ? 500 : 403, new RegExp(`^${app.url}/notes$`));
    if (nextjs) {
      problems.expectConsole(/Minified React error #441|Server Components render/); // the browser is told no reason
      problems.expectHttp(401, new RegExp(`^${app.url}/auth/me$`)); // @matura/react asks who is there, on the start page too
    }
    const refused = page.waitForResponse((r) => r.url() === `${app.url}/notes` && r.request().method() === "POST");
    await add(page, "As a reader");
    expect((await refused).status()).toBe(nextjs ? 500 : 403);
    if (nextjs) await expect(page.getByRole("heading", { level: 1, name: "That did not work" })).toBeVisible();
    else expect((await refused).headers()["matura-error"]).toBe("forbidden");
    await page.goto(`${app.url}/notes`);
    await expect(page.getByText("Your role lets you read notes.")).toBeVisible();
    await expect(page.getByLabel("New note")).toHaveCount(0);
    await expect(list(page)).toHaveText("As an admin");
    problems.expectHttp(403, new RegExp(`^${app.url}/admin$`));
    problems.expectHttp(404, new RegExp(`^${app.url}/favicon.ico$`)); // a refusal's page may name no icon
    problems.expectConsole(/favicon\.ico/); // which its Content-Security-Policy then refuses
    const admin = await page.goto(`${app.url}/admin`);
    expect(admin!.status()).toBe(403);
    expect(admin!.headers()["matura-error"]).toBe("forbidden");

    // the person's sessions, asked with the token of another one of theirs
    const sessions = async () => (await member.api<{ items: { current: boolean; clients: string[] }[] }>("GET", "/v1/me/sessions")).items.filter((s) => !s.current);
    await page.goto(`${app.url}/notes`);
    expect((await sessions()).map((s) => s.clients)).toEqual([[app.slug]]);
    const opened = atKeycloak(page);
    await signOut(page, app);
    await expect(page).toHaveURL(`${app.url}/`);
    expect(await sessions(), "the backend's call ended Keycloak's session").toEqual([]);
    expect(opened, "without the browser").toEqual([]);
    await page.goto(`${app.url}/notes`);
    await expect(form(page)).toBeVisible();
    await page.goto(`${MATURA}/portal/`);
    await expect(form(page)).toBeVisible();
  });
}

/** examples/mcp/agent.py, in the server's container, as this agent. */
function agent(who: { client_id: string; client_secret: string }, args: string[], input = "") {
  const [command, ...rest] = (process.env.MATURA_E2E_AGENT ?? "python ../examples/mcp/agent.py").split(" ");
  const run = spawnSync(command!, [...rest, ...args], {
    input, encoding: "utf8", timeout: 60_000, env: { ...process.env, AGENT_CLIENT_ID: who.client_id, AGENT_CLIENT_SECRET: who.client_secret },
  });
  return { status: run.status, said: `${run.stdout}${run.stderr}${run.error ?? ""}` };
}

test("MCP: an agent calls the tools its role allows, for itself and for a person", async ({ browser, fresh, problems }) => {
  test.setTimeout(120_000);
  const express = WEB.find((a) => a.slug === "notes-express")!;
  const { owner, member, north } = await cast(browser, [express.slug, MCP.slug], "reader");
  const make = (name: string, role: string) => owner.api<{ client_id: string; client_secret: string }>("POST", `/v1/tenants/${north.id}/agents`, {
    kind: "agent", name, grants: [{ app: MCP.slug, role }],
  });
  const writer = await make("Writer", "writer");
  const reader = await make("Reader", "reader");

  const own = agent(writer, ["Plan the launch"]);
  expect(own, own.said).toMatchObject({ status: 0, said: expect.stringMatching(/tools: .*add_note[^]*notes: .*Plan the launch/) });
  const less = agent(reader, ["Not mine to add"]);
  expect(less, less.said).toMatchObject({ status: 1, said: expect.stringMatching(/refused: .*note\.write/) });

  // for a person, what both may do; the person's token must name the agent (docs/guide/agents.md §3)
  const kc = await keycloakAdmin();
  await kc.addAudience(express.slug, writer.client_id);
  const tokenOf = async (email: string) => {
    const { access_token, error, error_description } = await tokensOf(await fresh(), problems, express, email, north.slug);
    expect(access_token, `${error}: ${error_description}`).toBeTruthy();
    return access_token!;
  };
  const forOwner = agent(writer, ["--for", "-", "For the owner"], await tokenOf(owner.email));
  expect(forOwner, forOwner.said).toMatchObject({ status: 0, said: expect.stringContaining("For the owner") });
  const forReader = agent(writer, ["--for", "-", "For a reader"], await tokenOf(member.email));
  expect(forReader, forReader.said).toMatchObject({ status: 1, said: expect.stringMatching(/refused: .*note\.write/) });

  // a client without a token learns where to get one
  const bare = await fetch(`${MCP.url}/mcp`, { method: "POST", headers: { "content-type": "application/json" }, body: "{}" });
  expect(bare.status).toBe(401);
  const metadata = /resource_metadata="([^"]+)"/.exec(bare.headers.get("www-authenticate") ?? "")![1]!;
  expect(await (await fetch(metadata)).json()).toMatchObject({ resource: `${MCP.url}/mcp`, authorization_servers: [REALM] });
});
