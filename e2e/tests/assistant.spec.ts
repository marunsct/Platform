// SPDX-License-Identifier: Apache-2.0
// The in-product assistant (docs/guide/assistant.md): an operator configures the model on Installation › Assistant,
// and an owner asks for a change, confirms the card it proposes, and finds the change in the audit log marked "via
// assistant". The model is the development "fake" (MATURA_ASSISTANT_FAKE_SCRIPT, e2e/fixtures/assistant-fake.json),
// so nothing is sent to a real provider; the connection test goes to an address that cannot exist.
import { api } from "../support/api";
import { tokenOf } from "../support/people";
import { expect, seed, test, visit, type Role } from "../support/portal";
import type { Browser } from "@playwright/test";
import { MATURA } from "../support/env";
import { stateFile } from "../support/portal";

const PATH = "/admin/v1/assistant";

async function caller(browser: Browser, role: Role) {
  const context = await browser.newContext({ baseURL: MATURA, storageState: stateFile(role) });
  const call = api(await tokenOf(await context.newPage()));
  await context.close();
  return call;
}

test.describe.configure({ mode: "serial" });

test.afterAll(async ({ browser }) => {
  // the other tests run with the assistant off, as an installation starts
  const operator = await caller(browser, "operator");
  await operator("PATCH", PATH, { enabled: false });
});

test("operator: the model configuration page stores a local model, and never shows a key again", async ({ as }) => {
  test.setTimeout(120_000);
  const page = await as("operator");
  await visit(page, "/operator/assistant", "Assistant");
  const status = page.getByRole("region", { name: "Status" });
  await expect(status).toContainText("Off");

  await page.getByRole("radio", { name: /Local model/ }).check();
  // .invalid never resolves: the test reaches no server at all
  await page.getByLabel("Address").fill("http://model.e2e.invalid:11434/v1");
  await page.getByLabel("Model name").fill("llama3.1");
  await page.getByLabel("Where answers come from").fill("Model: Llama, running on this installation");
  await page.getByLabel("What it may do").selectOption("read");
  await page.getByRole("button", { name: "Test connection" }).click();
  await expect(page.getByRole("status").filter({ hasText: "The connection test failed" })).toBeVisible({ timeout: 30_000 });
  await expect(page.getByText("the server was not reached")).toBeVisible();
  await page.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Assistant configuration saved")).toBeVisible();

  await page.reload();
  await expect(page.getByLabel("Address")).toHaveValue("http://model.e2e.invalid:11434/v1");
  await expect(page.getByLabel("Model name")).toHaveValue("llama3.1");
  await expect(page.getByLabel("What it may do")).toHaveValue("read");
  await expect(status).toContainText("Off"); // saving does not turn it on

  // a key typed in is sealed and never comes back, to the page or to the API
  const key = `e2e-local-key-${seed().run}`;
  await page.getByLabel("API key").fill(key);
  await page.getByRole("button", { name: "Save" }).click();
  await expect(page.getByRole("group", { name: "API key" })).toContainText("Key set");
  await page.reload();
  await expect(page.getByRole("group", { name: "API key" })).toContainText("Fingerprint");
  expect(await page.content()).not.toContain(key);
});

test("owner: asks for a change, confirms the card, and the audit log says it came via the assistant", async ({ as, browser }) => {
  test.setTimeout(120_000);
  const { tenant } = seed();
  const operator = await caller(browser, "operator");
  // the development model, on for every organisation; saving starts its script again at the first reply
  const settings = await operator<{ api_key_set: boolean }>("PATCH", PATH, {
    enabled: true, provider: "fake", base_url: "", model: "fake", label: "Model: the development fake", level: "all", tenant_default: "on",
  });
  expect(JSON.stringify(settings)).not.toContain("e2e-local-key"); // the earlier key went with the address

  const page = await as("owner");
  await visit(page, `/t/${tenant.id}`, tenant.name);
  await page.getByRole("button", { name: "Assistant", exact: true }).click();
  const panel = page.getByRole("complementary", { name: "Assistant" });
  const message = panel.getByLabel("Message to the assistant");
  await message.fill("Create a workspace called Launch planning");
  await message.press("Enter");

  const card = panel.getByRole("group", { name: "Proposed change: Create the workspace Launch planning" });
  await expect(card).toBeVisible({ timeout: 30_000 });
  await expect(panel.getByRole("log", { name: "Conversation" })).toContainText("Nothing changes until you confirm the card.");
  const owner = await caller(browser, "owner");
  const before = await owner<{ items: { name: string }[] }>("GET", `/v1/tenants/${tenant.id}/workspaces`);
  expect(before.items.map((w) => w.name)).not.toContain("Launch planning"); // proposing changed nothing

  await card.getByRole("button", { name: "Confirm" }).click();
  await expect(card).toContainText("Done.");
  const after = await owner<{ items: { name: string }[] }>("GET", `/v1/tenants/${tenant.id}/workspaces`);
  expect(after.items.map((w) => w.name)).toContain("Launch planning");

  await visit(page, `/t/${tenant.id}/audit`, "Audit log");
  const row = page.getByRole("row").filter({ hasText: "workspace.created" }).filter({ hasText: "via assistant" });
  await expect(row.first()).toBeVisible();
  const events = await owner<{ items: { action: string; actor: { via?: { kind: string; conversation?: string } } }[] }>(
    "GET", `/v1/tenants/${tenant.id}/audit?action=workspace.created`);
  expect(events.items.some((e) => e.actor.via?.kind === "assistant" && !!e.actor.via.conversation)).toBe(true);
});
