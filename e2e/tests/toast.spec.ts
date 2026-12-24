// SPDX-License-Identifier: Apache-2.0
// What a change made in a dialog reports is over the dialog and can be used there: only a real browser has the top
// layer, and the inertness of everything outside a modal dialog.
import { api, keycloakAdmin } from "../support/api";
import { tokenOf } from "../support/people";
import { expect, seed, signIn, test, visit } from "../support/portal";

test("a toast is over the Manage member sheet, on a desktop and on a phone", async ({ fresh, problems }) => {
  problems.expectHttp(403, /\/members\/[^/]+\/sessions$/); // not governed yet
  test.setTimeout(120_000);
  const { run } = seed();
  const keycloak = await keycloakAdmin();
  // people of this test's own: the seeded ones are not deactivated
  const person = async (who: string) => {
    const email = `${who}@toast-${run}.test`;
    await keycloak.createUser(email, who);
    const page = await fresh();
    await page.goto("/portal/account");
    await signIn(page, email);
    return { email, page, call: api(await tokenOf(page)) };
  };
  const owner = await person("owner");
  const member = await person("member");
  const tenant = await owner.call("POST", "/v1/tenants", { slug: `toast-${run}`, name: `Toast ${run}` });
  const invitation = await owner.call("POST", `/v1/tenants/${tenant.id}/invitations`, { email: member.email });
  await member.call("POST", "/v1/invitations:accept", { token: new URL(invitation.accept_url).searchParams.get("token") });

  const page = owner.page;
  await visit(page, `/t/${tenant.id}/members`, "Members");
  await page.getByRole("row", { name: new RegExp(member.email) }).getByRole("button", { name: "Manage" }).click();
  const sheet = page.getByRole("dialog").filter({ has: page.getByRole("heading", { name: /^Manage / }) });
  const reported = async (words: RegExp) => {
    // inside the open dialog: outside it, a screen reader is told nothing
    const toast = sheet.getByRole("status").filter({ hasText: words });
    await expect(toast).toBeVisible();
    await expect
      .poll(() =>
        toast.evaluate((el) => {
          const box = el.getBoundingClientRect();
          return el.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2));
        }),
      )
      .toBe(true);
    await toast.getByRole("button", { name: "Dismiss" }).click();
    await expect(toast).toBeHidden();
    await expect(sheet).toBeVisible();
  };

  await page.setViewportSize({ width: 1280, height: 800 });
  await sheet.getByRole("button", { name: "Deactivate" }).click();
  await page.getByRole("dialog").filter({ hasText: "They stay a member" }).getByRole("button", { name: "Deactivate" }).click();
  await reported(/ is deactivated$/);

  await page.setViewportSize({ width: 390, height: 844 });
  await sheet.getByRole("button", { name: "Reactivate" }).click();
  await reported(/ is active again$/);
});
