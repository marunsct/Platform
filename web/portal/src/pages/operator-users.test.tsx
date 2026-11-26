// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The operator area's users: search and pages, one account with its organisations, and what is done to it.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const user = (id: string, over: Record<string, unknown> = {}) => ({ id, email: `${id}@acme.test`, email_verified: true, display_name: id.toUpperCase(), locale: null, kind: "human", status: "active", version: 1, updated_at: "2026-01-01T00:00:00Z", ...over });
const tenants = [{ id: "t9", slug: "acme", name: "Acme", status: "active" }];

function routes(state: { status: string }, over: Routes = {}, sent: unknown[] = []): Routes {
  return {
    ...signedIn(null, true),
    "GET /admin/v1/users/bob": () => ({ body: { ...user("bob", { status: state.status }), tenants } }),
    "PATCH /admin/v1/users/bob": (body) => {
      sent.push(body);
      state.status = (body as { status: string }).status;
      return { body: user("bob", { status: state.status }) };
    },
    "POST /admin/v1/users/bob:revoke-tokens": { status: 204 },
    "DELETE /admin/v1/users/bob": () => {
      state.status = "deleted";
      return { status: 204 };
    },
    ...over,
  };
}

const press = (name: string) => fireEvent.click(screen.getByRole("button", { name }));

describe("the users table", () => {
  it("searches when typing pauses and loads the page after the last id", async () => {
    const first = Array.from({ length: 50 }, (_, i) => user(`u${i}`));
    let page = 0;
    const { calls } = renderPortal("/operator/users", { ...signedIn(null, true), "GET /admin/v1/users": () => ({ body: { items: page++ === 0 ? first : [user("last")] } }) });
    await screen.findByRole("link", { name: "U0" });
    press("Load more");
    await screen.findByRole("link", { name: "LAST" });
    expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();
    expect(calls).toContain("GET /admin/v1/users?after=u49&limit=50");
    fireEvent.change(screen.getByLabelText("Search users"), { target: { value: "bob" } });
    await waitFor(() => expect(calls).toContain("GET /admin/v1/users?q=bob&limit=50"));
    screen.getByRole("link", { name: "Users" });
  });
});

describe("a user's page", () => {
  it("shows the organisations, deactivates after asking, reactivates and revokes tokens", async () => {
    const sent: unknown[] = [];
    const { calls } = renderPortal("/operator/users/bob", routes({ status: "active" }, {}, sent));
    const orgs = await screen.findByRole("region", { name: "Organisations" });
    within(orgs).getByRole("link", { name: "Acme" });
    press("Deactivate");
    expect(sent).toEqual([]);
    press("Deactivate them");
    await screen.findByText("Account deactivated");
    fireEvent.click(await screen.findByRole("button", { name: "Reactivate" }));
    await screen.findByText("Account reactivated");
    expect(sent).toEqual([{ status: "deactivated" }, { status: "active" }]);
    press("Revoke tokens");
    press("Revoke them");
    await screen.findByText("Tokens revoked");
    expect(calls).toContain("POST /admin/v1/users/bob:revoke-tokens");
  });

  it("deletes only once the address is typed, and then offers nothing more", async () => {
    const { calls } = renderPortal("/operator/users/bob", routes({ status: "active" }));
    await screen.findByRole("button", { name: "Delete" });
    press("Delete");
    const confirm = screen.getByRole("button", { name: "Delete user" });
    expect(confirm).toHaveProperty("disabled", true);
    fireEvent.change(screen.getByLabelText("Type their email address to confirm"), { target: { value: "bob@acme.test" } });
    fireEvent.click(confirm);
    await screen.findByText("User deleted");
    expect(calls).toContain("DELETE /admin/v1/users/bob");
    await waitFor(() => expect(screen.queryByRole("button", { name: "Revoke tokens" })).toBeNull());
  });

  it("names the organisations that would be left without an owner", async () => {
    const refusal = problem(409, "last-owner", "the user is the only owner of 1 tenant(s)");
    refusal.body = { ...(refusal.body as object), tenants: ["t9"] };
    renderPortal("/operator/users/bob", routes({ status: "active" }, { "DELETE /admin/v1/users/bob": refusal }));
    await screen.findByRole("button", { name: "Delete" });
    press("Delete");
    fireEvent.change(screen.getByLabelText("Type their email address to confirm"), { target: { value: "bob@acme.test" } });
    press("Delete user");
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("only owner");
    expect(within(alert).getByRole("listitem").textContent).toBe("Acme");
  });

  it("offers an operator's own account, and an agent, token revocation only", async () => {
    renderPortal("/operator/users/u1", { ...signedIn(null, true), "GET /admin/v1/users/u1": { body: { ...user("u1"), tenants: [] } } });
    await screen.findByRole("button", { name: "Revoke tokens" });
    expect(screen.queryByRole("button", { name: "Deactivate" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Delete" })).toBeNull();
  });

  it("is not there for anyone else", async () => {
    const { calls } = renderPortal("/operator/users/bob", { ...signedIn("owner") });
    await screen.findByText("Page not found");
    expect(calls.some((c) => c.includes("/admin/v1/"))).toBe(false);
  });
});
