// SPDX-License-Identifier: Apache-2.0
// The audit log's export, and a streaming destination that cannot be reached.
import { readFileSync } from "node:fs";
import { expect, seed, test, visit } from "../support/portal";

test("owner: exports today's events and sees why a destination fails", async ({ as }) => {
  const { tenant } = seed();
  const page = await as("owner");
  await visit(page, `/t/${tenant.id}/audit`, "Audit log");
  // sentences in the rows, the code in an opened one
  await page.getByLabel("What").selectOption({ label: "Organisation" });
  const created = page.getByRole("row").filter({ hasText: "created this organisation." });
  await expect(created).toHaveCount(1);
  await expect(created).not.toContainText("tenant.created");
  await created.getByRole("button").click();
  await expect(created).toContainText("tenant.created");
  await page.getByRole("button", { name: "Clear" }).click();

  const d = new Date();
  const today = `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
  await page.getByLabel("From").fill(today);
  await page.getByLabel("To", { exact: true }).fill(today);
  const [download] = await Promise.all([page.waitForEvent("download"), page.getByRole("button", { name: "Export", exact: true }).click()]);
  expect(download.suggestedFilename()).toBe(`audit-${tenant.slug}-from-${today}-to-${today}.ndjson`);
  const events = readFileSync((await download.path())!, "utf8").trim().split("\n").map((l) => JSON.parse(l));
  expect(events.map((e) => e.action)).toContain("tenant.created");
  expect(events.every((e) => e.tenant_id === tenant.id && e.hash)).toBe(true);

  await page.getByRole("tab", { name: "Streaming destinations" }).click();
  await page.getByRole("button", { name: "Add destination" }).click();
  // a name that does not resolve
  const url = `https://siem-${seed().run}.invalid/matura`;
  await page.getByLabel("URL").fill(url);
  await page.getByRole("dialog").getByRole("button", { name: "Add", exact: true }).click();
  await expect(page.getByLabel("Signing secret", { exact: true })).toHaveValue(/^whsec_/);
  await page.getByRole("button", { name: "Done" }).click();
  const row = page.getByRole("row", { name: new RegExp(url) });
  await expect(row).toContainText("unreachable", { timeout: 30_000 });
  await expect(row).toContainText("failing");
  await row.getByRole("button", { name: "Pause" }).click();
  await expect(row).toContainText("paused");
  await row.getByRole("button", { name: "Delete" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Delete" }).click();
  await expect(row).toHaveCount(0);
});
