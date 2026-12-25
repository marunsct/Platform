// SPDX-License-Identifier: Apache-2.0
// Role collections and access only through roles (docs/review/2026-11-30-portals-roles-linking.md §2, acceptance checks
// 13 to 15 and 20): a collection is made and changed on its page and given to a person, whose portal follows; a grant
// it made cannot be revoked by hand; an invitation that names one gives its roles; an invitation that names nothing
// warns; and the review after the change lists what the earlier rule probably gave, for an owner to revoke.
import { execFileSync } from "node:child_process";
import type { Browser } from "@playwright/test";
import { TILES, tilesApp } from "../support/app";
import { PSQL } from "../support/env";
import { callerAs, pageOf, personWith } from "../support/people";
import { expect, loaded, seed, test, visit } from "../support/portal";

interface Grant { id: string; app: string; role: string; sources?: { kind: string; name?: string }[] }

/** A new person, invited by the seeded owner and joined: their email, user id, own API and sign-in cookies. */
async function newMember(browser: Browser, owner: Awaited<ReturnType<typeof callerAs>>, who: string, tid: string, body: Record<string, unknown> = {}) {
  const person = await personWith(browser, who, []);
  const invitation = await owner<{ accept_url: string }>("POST", `/v1/tenants/${tid}/invitations`, { email: person.email, tenant_role: "member", ...body });
  await person.api("POST", "/v1/invitations:accept", { token: new URL(invitation.accept_url).searchParams.get("token") });
  const me = await person.api<{ user: { id: string } }>("GET", "/v1/me");
  return { ...person, id: me.user.id };
}

const grantsOf = async (call: Awaited<ReturnType<typeof callerAs>>, tid: string, user: string) =>
  (await call<{ items: Grant[] }>("GET", `/v1/tenants/${tid}/grants?user_id=${user}`)).items;

test("a role collection gives its roles to the people who hold it, and their portal follows", async ({ as, browser, problems }) => {
  test.setTimeout(180_000);
  const { run, tenant } = seed();
  const owner = await callerAs(browser, "owner");
  await tilesApp(await callerAs(browser, "operator"), [{ api: owner, id: tenant.id }]);
  const analyst = await newMember(browser, owner, "analyst", tenant.id);
  const name = `Analyst ${run}`;

  const page = await as("owner");
  await visit(page, `/t/${tenant.id}/collections`, "Role collections");
  await page.getByRole("button", { name: "New collection" }).first().click();
  const made = page.getByRole("dialog").filter({ hasText: "New collection" });
  await made.getByLabel("Name").fill(name);
  await made.getByRole("button", { name: "Create" }).click();
  await loaded(page, name);

  // roles in two apps
  await page.getByRole("group", { name: TILES.name }).getByRole("checkbox", { name: "viewer" }).check();
  await page.getByRole("group", { name: "AgentCanvas" }).getByRole("checkbox", { name: "builder" }).check();
  const unsaved = page.getByRole("region", { name: "Unsaved changes" });
  await unsaved.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Collection saved")).toBeVisible();

  // given to a person
  await page.getByRole("tab", { name: "People" }).click();
  await page.getByRole("button", { name: "Add people" }).first().click();
  const adding = page.getByRole("dialog").filter({ hasText: `Add people to ${name}` });
  await adding.getByRole("combobox", { name: "Find a person" }).fill(analyst.email);
  await page.getByRole("option").filter({ hasText: analyst.email }).first().click();
  await adding.getByRole("button", { name: "Add", exact: true }).click();
  await expect(page.getByRole("table", { name: "People who hold it" })).toContainText(analyst.email);

  let grants = await grantsOf(owner, tenant.id, analyst.id);
  expect(grants.map((g) => `${g.app}:${g.role}`).sort()).toEqual(["agentcanvas:builder", `${TILES.slug}:viewer`]);
  const tiles = grants.find((g) => g.app === TILES.slug)!;
  expect(tiles.sources?.some((s) => s.kind === "collection")).toBe(true);

  // the person's portal shows the app
  const person = await pageOf(browser, analyst.cookies, problems);
  await person.page.goto("/portal/");
  await expect(person.page).toHaveURL(new RegExp(`/portal/o/${tenant.slug}$`));
  await loaded(person.page, "Your apps");
  await expect(person.page.getByRole("link", { name: `Open ${TILES.name}` })).toBeVisible();

  // a grant the collection made is not revoked by hand: the answer names the collection
  await expect(owner("DELETE", `/v1/tenants/${tenant.id}/grants/${tiles.id}`)).rejects.toThrow(new RegExp(`409[\\s\\S]*${name}`));

  // taking the role out of the collection takes it from everyone who holds it, and the tile goes
  await page.getByRole("tab", { name: "Roles" }).click();
  await page.getByRole("group", { name: TILES.name }).getByRole("checkbox", { name: "viewer" }).uncheck();
  await unsaved.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Collection saved").first()).toBeVisible();
  await expect.poll(async () => (await grantsOf(owner, tenant.id, analyst.id)).map((g) => `${g.app}:${g.role}`)).toEqual(["agentcanvas:builder"]);
  await person.page.reload();
  await loaded(person.page, "Your apps");
  await expect(person.page.getByText("No apps yet")).toBeVisible(); // AgentCanvas has no launch address
  await person.close();

  const audit = await owner<{ items: unknown[] }>("GET", `/v1/tenants/${tenant.id}/audit?action=role_collection.assigned`);
  expect(audit.items.length).toBeGreaterThan(0);
});

test("an invitation that names a collection gives its roles; one that names nothing warns", async ({ as, browser }) => {
  test.setTimeout(150_000);
  const { run, tenant } = seed();
  const owner = await callerAs(browser, "owner");
  await tilesApp(await callerAs(browser, "operator"), [{ api: owner, id: tenant.id }]);
  const name = `Readers ${run}`;
  await owner("POST", `/v1/tenants/${tenant.id}/role-collections`, { name, items: [{ app: TILES.slug, role: "viewer" }] });
  const reader = await personWith(browser, "reader", []);

  const page = await as("owner");
  await visit(page, `/t/${tenant.id}/invitations`, "Invitations");
  await page.getByRole("button", { name: "Invite people" }).first().click();
  const dialog = page.getByRole("dialog").filter({ hasText: "Invite someone" });
  await dialog.getByLabel("Email").fill(reader.email);
  const warning = dialog.getByText("This person will be a member with no access to any app.");
  await expect(warning).toBeVisible();
  await dialog.getByRole("combobox", { name: "Add a collection" }).fill("Readers");
  await page.getByRole("option").filter({ hasText: name }).click();
  await expect(dialog.getByRole("list", { name: "Chosen: collections" })).toContainText(name);
  await expect(warning).toHaveCount(0);
  await dialog.getByRole("button", { name: "Send invitation" }).click();
  const sent = page.getByRole("dialog").filter({ hasText: "Invitation sent" });
  const link = await sent.getByLabel("Invitation link").inputValue();
  await sent.getByRole("button", { name: "Done" }).click();

  await reader.api("POST", "/v1/invitations:accept", { token: new URL(link).searchParams.get("token") });
  const me = await reader.api<{ user: { id: string } }>("GET", "/v1/me");
  const grants = await grantsOf(owner, tenant.id, me.user.id);
  expect(grants.map((g) => `${g.app}:${g.role}`)).toEqual([`${TILES.slug}:viewer`]);
});

test("an app enabled for every member is on a member's portal", async ({ browser, problems }) => {
  test.setTimeout(150_000);
  const owner = await personWith(browser, "opener", ["Open"]);
  const org = owner.orgs[0]!;
  await tilesApp(await callerAs(browser, "operator"), [{ api: owner.api, id: org.id }]);
  await owner.api("DELETE", `/v1/tenants/${org.id}/apps/${TILES.slug}`);
  const member = await newMember(browser, owner.api, "reader-of-all", org.id);

  const { page, close } = await pageOf(browser, owner.cookies, problems);
  await page.goto(`/portal/t/${org.id}/apps`);
  await loaded(page, "App access");
  const card = page.getByRole("region", { name: TILES.name, exact: true });
  await card.getByRole("button", { name: "Enable" }).click();
  const dialog = page.getByRole("dialog").filter({ hasText: `Enable ${TILES.name}` });
  await expect(dialog.getByRole("radio", { name: /^Nobody yet/ })).toBeChecked();
  await dialog.getByRole("radio", { name: /^Every member/ }).check();
  await dialog.getByRole("button", { name: "Enable" }).click();
  await expect(card.getByRole("link", { name: /^everyone who joins gets / })).toBeVisible();
  await close();

  const person = await pageOf(browser, member.cookies, problems);
  await person.page.goto("/portal/");
  await loaded(person.page, "Your apps");
  await expect(person.page.getByRole("link", { name: `Open ${TILES.name}` })).toBeVisible();
  await person.close();
});

test("the review after the change lists what the earlier rule probably gave, and revokes what the owner selects", async ({ browser, problems }) => {
  test.skip(!PSQL, "MATURA_E2E_PSQL is not set");
  test.setTimeout(180_000);
  const owner = await personWith(browser, "reviewer", ["Review"]);
  const org = owner.orgs[0]!;
  await tilesApp(await callerAs(browser, "operator"), [{ api: owner.api, id: org.id }]);
  // what the earlier rule did: the suggested role, given within seconds of joining
  const member = await personWith(browser, "earlier", []);
  const invitation = await owner.api<{ accept_url: string }>("POST", `/v1/tenants/${org.id}/invitations`, { email: member.email, tenant_role: "member" });
  await member.api("POST", "/v1/invitations:accept", { token: new URL(invitation.accept_url).searchParams.get("token") });
  const me = await member.api<{ user: { id: string } }>("GET", "/v1/me");
  await owner.api("POST", `/v1/tenants/${org.id}/grants`, { user_id: me.user.id, app: TILES.slug, role: "viewer" });
  // ... before the change: a new organisation has none to come, so its change is moved to after these grants, as in an
  // organisation an upgrade found
  const [cmd, ...args] = PSQL.split(/\s+/);
  execFileSync(cmd!, [...args, "-v", "ON_ERROR_STOP=1", "-tAc", `UPDATE tenant SET access_v2_at = now(), access_reviewed_at = NULL WHERE id = '${org.id}'`], { stdio: "pipe" });

  const { page, close } = await pageOf(browser, owner.cookies, problems);
  await page.goto(`/portal/t/${org.id}/apps?review=defaults`);
  await loaded(page, "Review access");
  const row = page.getByRole("checkbox", { name: new RegExp(`^Select .*, viewer in (${TILES.name}|${TILES.slug})$`) });
  await expect(row).toHaveCount(1);
  await row.check();
  await page.getByRole("button", { name: "Revoke selected" }).first().click();
  const confirm = page.getByRole("dialog").filter({ hasText: "Revoke 1 role?" });
  await confirm.getByRole("button", { name: "Revoke" }).click();
  await expect.poll(async () => (await grantsOf(owner.api, org.id, me.user.id)).length).toBe(0);
  await expect(page.getByText("Nothing to review").first()).toBeVisible();
  await close();
});
