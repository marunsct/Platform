// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// My account: the person's own data, to take along or to delete.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const routes = (over: Routes = {}): Routes => ({ ...signedIn("owner"), "GET /v1/me/identities": { body: { identities: [], providers: [] } }, ...over });
afterEach(() => vi.restoreAllMocks());

async function askToDelete() {
  fireEvent.click(await screen.findByRole("button", { name: "Delete my account" }));
  const dialog = within(await screen.findByRole("dialog", { name: "Delete your account?" }));
  const go = dialog.getByRole("button", { name: "Delete my account" });
  expect(go).toHaveProperty("disabled", true);
  fireEvent.change(dialog.getByLabelText("Type ann@acme.test to confirm"), { target: { value: "ann@acme.test" } });
  fireEvent.click(go);
  return dialog;
}

describe("my own data", () => {
  it("is saved as a file", async () => {
    const saved: string[] = [];
    URL.createObjectURL = vi.fn(() => "blob:x");
    URL.revokeObjectURL = vi.fn();
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
      saved.push(this.download);
    });
    renderPortal("/account", routes({ "GET /v1/me/export": { body: { user: { id: "u1" } } } }));
    fireEvent.click(await screen.findByRole("button", { name: "Download my data" }));
    await waitFor(() => expect(saved).toEqual(["matura-my-data.json"]));
  });

  it("is deleted once the address is typed, and the person is signed out", async () => {
    const { calls, auth } = renderPortal("/account", routes({ "DELETE /v1/me": { status: 204 } }));
    await askToDelete();
    await waitFor(() => expect(auth.signOut).toHaveBeenCalled());
    expect(calls.filter((c) => c.startsWith("DELETE"))).toEqual(["DELETE /v1/me"]);
  });

  it("stays while they are an organisation's last owner, which is named", async () => {
    const refusal = problem(409, "last-owner", "the user is the only owner of 1 tenant(s)");
    const { auth } = renderPortal("/account", routes({ "DELETE /v1/me": { ...refusal, body: { ...(refusal.body as object), tenants: ["t1"] } } }));
    const dialog = await askToDelete();
    expect((await dialog.findByRole("alert")).textContent).toContain("You are the last owner of Acme. Make someone else an owner first");
    expect(auth.signOut).not.toHaveBeenCalled();
  });
});
