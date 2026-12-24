// SPDX-License-Identifier: Apache-2.0
// Dialog behaviour that only a real browser has: <dialog> focus and where the click of a drag lands.
import { clickBackdrop, expect, seed, test, visit } from "../support/portal";

test("a form dialog focuses its field and keeps what was typed when a selection is dragged out", async ({ as }) => {
  const { tenant } = seed();
  const page = await as("owner");
  await visit(page, `/t/${tenant.id}/invitations`, "Invitations");
  await page.getByRole("button", { name: "Invite people" }).first().click();
  const email = page.getByRole("dialog").getByLabel("Email");
  await expect(email).toBeFocused();
  await page.keyboard.type("half-typed@portal.e2e.test");
  const box = (await email.boundingBox())!;
  await page.mouse.move(box.x + 40, box.y + box.height / 2);
  await page.mouse.down();
  await page.mouse.move(5, 5);
  await page.mouse.up();
  await expect(email).toHaveValue("half-typed@portal.e2e.test");
  await clickBackdrop(page); // nor does a click outside lose it
  await expect(email).toHaveValue("half-typed@portal.e2e.test");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toBeHidden();
  await page.getByRole("button", { name: "Invite people" }).first().click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await clickBackdrop(page); // with nothing typed since it opened, a click outside closes it
  await expect(page.getByRole("dialog")).toBeHidden();
});

test("a destructive confirmation does not put the focus on its action", async ({ as }) => {
  const { tenant } = seed();
  const page = await as("owner");
  await visit(page, `/t/${tenant.id}/members`, "Members");
  await page.getByRole("button", { name: "Leave" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("button", { name: "Leave", exact: true })).not.toBeFocused();
  await page.keyboard.press("Enter");
  await visit(page, `/t/${tenant.id}/members`, "Members"); // still a member
});
