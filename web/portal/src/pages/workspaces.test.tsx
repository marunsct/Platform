// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Workspaces: archiving and restoring one, and no second one of the same name.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { expect, it } from "vitest";
import { renderPortal, signedIn, type Routes } from "../test/harness";

const ws = (id: string, name: string, over: object = {}) => ({ id, tenant_id: "t1", name, status: "active", is_default: false, version: 1, updated_at: "2026-12-01T00:00:00Z", ...over });

function routes(): Routes {
  let sales = ws("w2", "Sales");
  return {
    ...signedIn("owner"),
    "GET /v1/tenants/t1/workspaces": () => ({ body: { items: [ws("w1", "Default", { is_default: true }), sales] } }),
    "PATCH /v1/tenants/t1/workspaces/w2": (body) => ({ body: (sales = { ...sales, ...(body as object) }) }),
  };
}
const more = async (item: string) => {
  fireEvent.click(await screen.findByRole("button", { name: "More actions for Sales" }));
  fireEvent.click(await screen.findByRole("menuitem", { name: item }));
};
const row = async (name: RegExp) => within(await screen.findByRole("row", { name }));

it("archives a workspace after asking, restores it, and offers neither for the default one", async () => {
  const { calls } = renderPortal("/t/t1/workspaces", routes());
  await more("Archive");
  expect(calls.filter((c) => c.startsWith("PATCH"))).toEqual([]);
  fireEvent.click(within(await screen.findByRole("dialog", { name: "Archive Sales?" })).getByRole("button", { name: "Archive" }));
  await screen.findByText("Sales archived");
  await more("Restore");
  await screen.findByText("Sales restored");
  expect((await row(/^Default/)).queryByRole("button", { name: /More actions/ })).toBeNull();
});

it("does not take the name of another workspace", async () => {
  renderPortal("/t/t1/workspaces", routes());
  await row(/^Sales/);
  fireEvent.click(screen.getByRole("button", { name: "New workspace" }));
  const dialog = within(await screen.findByRole("dialog", { name: "New workspace" }));
  fireEvent.change(dialog.getByLabelText("Name"), { target: { value: " sales " } });
  await dialog.findByText("Another workspace has this name.");
  expect(dialog.getByRole("button", { name: "Create" })).toHaveProperty("disabled", true);
  fireEvent.change(dialog.getByLabelText("Name"), { target: { value: "Marketing" } });
  await waitFor(() => expect(dialog.getByRole("button", { name: "Create" })).toHaveProperty("disabled", false));
});
