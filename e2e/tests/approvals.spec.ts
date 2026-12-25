// SPDX-License-Identifier: Apache-2.0
// An app asks a person before an agent acts: the mail, the answer on My account, and the one use of it.
import { appApi, linkIn, mailTo } from "../support/api";
import { MATURA } from "../support/env";
import { callerAs, pageOf, personWith } from "../support/people";
import { expect, test } from "../support/portal";

test("a person approves what an agent wants to do, and the app goes on once", async ({ browser, problems }) => {
  test.setTimeout(120_000);
  const operator = await callerAs(browser, "operator");
  await operator("PUT", "/admin/v1/apps/reports", {
    slug: "reports", name: "Reports",
    auth: { redirect_uris: ["http://localhost:7779/callback"], public_client: true },
    permissions: [{ name: "report.send" }],
    roles: [{ name: "sender", permissions: ["report.send"] }],
    default_role: "sender", owner_role: "sender",
    tenancy: { modes: ["shared"], managers: ["app"] },
  });
  const { secret } = await operator<{ secret: string }>("POST", "/admin/v1/apps/reports/secrets", { label: "approvals test" });
  const person = await personWith(browser, "approver", ["Board"]);
  const org = person.orgs[0]!;
  await person.api("PUT", `/v1/tenants/${org.id}/apps/reports`);
  const agent = await person.api<{ id: string }>("POST", `/v1/tenants/${org.id}/agents`, { kind: "agent", name: "Report bot", grants: [{ app: "reports", role: "sender" }] });
  const me = await person.api<{ user: { id: string } }>("GET", "/v1/me");

  const app = appApi("reports", secret);
  const path = `/v1/apps/reports/tenants/${org.id}/approvals`;
  const ask = (id: string, summary: string) => app<{ url: string }>("POST", path, { id, person_id: me.user.id, agent_id: agent.id, permission: "report.send", summary });
  const { url } = await ask("first", "Send the weekly report to the board");
  expect(linkIn(await mailTo(person.email, "Reports asks for your approval"), `${MATURA}/portal/account`)).toBe(url);

  const { page, close } = await pageOf(browser, person.cookies, problems);
  await page.goto(url); // through sign-in and back to the request
  const request = page.getByRole("group", { name: "Request of Reports" });
  await expect(request).toContainText(`Report bot (agent) wants to use report.send in Reports, in ${org.name}.`);
  await expect(request).toContainText("Reports says: Send the weekly report to the board");
  await request.getByRole("button", { name: "Approve" }).click();
  await expect(request).toContainText("Approved. Reports can go on once.");
  await expect(app("POST", `${path}/first:use`)).resolves.toMatchObject({ state: "used" });
  await expect(app("POST", `${path}/first:use`)).rejects.toThrow(/409/);

  // the next one is found from the organisation's home
  await ask("second", "Send it to everybody");
  await page.goto(`/portal/t/${org.id}`);
  await page.getByRole("region", { name: "Requests waiting for you" }).getByRole("link", { name: "Answer" }).click();
  await page.getByRole("group", { name: "Request of Reports" }).filter({ hasText: "Send it to everybody" }).getByRole("button", { name: "Refuse" }).click();
  await expect(page.getByText("Refused.", { exact: true })).toBeVisible();
  await expect(app("POST", `${path}/second:use`)).rejects.toThrow(/409/);
  await close();
});
