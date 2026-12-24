// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Members: deactivate and reactivate, sessions, sign out and second-factor reset.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Role, type Routes } from "../test/harness";

const person = (user_id: string, name: string, tenant_role: Role, status = "active") => ({ tenant_id: "t1", user_id, tenant_role, status, joined_at: "2026-01-01T00:00:00Z", email: `${name.toLowerCase()}@acme.test`, display_name: name, kind: "human", version: 1 });

function routes(role: Role, state: { bob: string }, over: Routes = {}, sent: unknown[] = []): Routes {
  return {
    ...signedIn(role),
    "GET /v1/tenants/t1/members": () => ({ body: { items: [person("u1", "Ann", role), person("u2", "Bob", "member", state.bob), person("u3", "Olga", "owner")] } }),
    "GET /v1/tenants/t1/grants": { body: { items: [] } },
    "PATCH /v1/tenants/t1/members/u2": (body) => {
      sent.push(body);
      state.bob = (body as { status: string }).status;
      return { body: person("u2", "Bob", "member", state.bob) };
    },
    "GET /v1/tenants/t1/members/u2/sessions": { body: { items: [{ id: "s1", ip_address: "198.51.100.1", started_at: "2026-02-01T10:00:00Z", last_access_at: "2026-02-01T11:00:00Z", remember_me: false, clients: ["notes"] }] } },
    "POST /v1/tenants/t1/members/u2:sign-out": { status: 204 },
    "POST /v1/tenants/t1/members/u2:reset-mfa": { body: { removed: 2 } },
    ...over,
  };
}

const row = (name: string) => screen.findByRole("row", { name: new RegExp(name) });
const manage = async (name: string) => {
  fireEvent.click(within(await row(name)).getByRole("button", { name: "Manage" }));
  await screen.findByRole("heading", { name: `Manage ${name}` });
};
const confirm = (label: string) => fireEvent.click(screen.getAllByRole("button", { name: label }).at(-1)!);

describe("managing a member", () => {
  it("lists their sessions, signs them out and resets their second factors, each after asking", async () => {
    const { calls } = renderPortal("/t/t1/members", routes("owner", { bob: "active" }));
    await manage("Bob");
    await screen.findByText(/198.51.100.1/);
    fireEvent.click(screen.getByRole("button", { name: "Sign out everywhere" }));
    expect(calls).not.toContain("POST /v1/tenants/t1/members/u2:sign-out");
    confirm("Sign them out");
    await screen.findByText("Bob was signed out");
    fireEvent.click(screen.getByRole("button", { name: "Reset second factors" }));
    confirm("Reset");
    await screen.findByText("Bob's second factors were removed");
    expect(calls).toContain("POST /v1/tenants/t1/members/u2:reset-mfa");
  });

  it("deactivates and reactivates", async () => {
    const sent: unknown[] = [];
    const { calls } = renderPortal("/t/t1/members", routes("admin", { bob: "active" }, {}, sent));
    await manage("Bob");
    fireEvent.click(screen.getByRole("button", { name: "Deactivate" }));
    expect(sent).toEqual([]);
    confirm("Deactivate");
    await screen.findByText("Bob is deactivated");
    await waitFor(async () => expect((await row("Bob")).textContent).toContain("deactivated"));
    expect(screen.queryByRole("button", { name: "Sign out everywhere" })).toBeNull();
    // the server has no sessions to show for a deactivated member: they are not asked for again
    expect(calls.filter((c) => c.endsWith("/u2/sessions"))).toHaveLength(1);
    fireEvent.click(await screen.findByRole("button", { name: "Reactivate" }));
    await screen.findByText("Bob is active again");
    expect(sent).toEqual([{ status: "deactivated" }, { status: "active" }]);
  });

  it("shows why sessions are not the organisation's to see, and offers only deactivation", async () => {
    renderPortal("/t/t1/members", routes("owner", { bob: "active" }, { "GET /v1/tenants/t1/members/u2/sessions": problem(403, "not-governed", "your organisation does not govern this account") }));
    await manage("Bob");
    await screen.findByText(/does not govern this account/);
    expect(screen.queryByRole("button", { name: "Sign out everywhere" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Reset second factors" })).toBeNull();
    screen.getByRole("button", { name: "Deactivate" });
  });

  it("shows the server's reason when it refuses", async () => {
    renderPortal("/t/t1/members", routes("owner", { bob: "active" }, { "PATCH /v1/tenants/t1/members/u2": problem(422, "invalid", "a tenant needs at least one active owner; make someone else owner first") }));
    await manage("Bob");
    fireEvent.click(screen.getByRole("button", { name: "Deactivate" }));
    confirm("Deactivate");
    await screen.findByText(/at least one active owner/);
  });

  it("is not offered for oneself, to an admin for an owner, or to a member", async () => {
    renderPortal("/t/t1/members", routes("admin", { bob: "active" }));
    within(await row("Bob")).getByRole("button", { name: "Manage" });
    expect(within(await row("Ann")).queryByRole("button", { name: "Manage" })).toBeNull();
    expect(within(await row("Olga")).queryByRole("button", { name: "Manage" })).toBeNull();
  });

  it("asks before a role is changed: an arrow key on the select saves nothing, and Cancel leaves it", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/members", routes("owner", { bob: "active" }, { "PATCH /v1/tenants/t1/members/u2": (body) => (sent.push(body), { body: person("u2", "Bob", (body as { tenant_role: Role }).tenant_role) }) }));
    const role = within(await row("Bob")).getByRole("combobox", { name: "Role of Bob" }) as HTMLSelectElement;
    fireEvent.change(role, { target: { value: "owner" } }); // what a browser sends for an arrow key
    let ask = await screen.findByRole("dialog", { name: "Make Bob an owner?" });
    expect(ask.textContent).toContain("delete the organisation");
    fireEvent.click(within(ask).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect([role.value, sent]).toEqual(["member", []]);
    fireEvent.change(role, { target: { value: "admin" } });
    ask = await screen.findByRole("dialog", { name: "Make Bob an admin?" });
    fireEvent.click(within(ask).getByRole("button", { name: "Change role" }));
    await screen.findByText("Bob is now admin");
    expect(sent).toEqual([{ tenant_role: "admin" }]);
  });

  it("asks before one's own role is changed", async () => {
    renderPortal("/t/t1/members", routes("owner", { bob: "active" }, { "PATCH /v1/tenants/t1/members/u1": problem(422, "invalid", "a tenant needs at least one active owner; make someone else owner first") }));
    fireEvent.change(within(await row("Ann")).getByRole("combobox", { name: "Role of Ann" }), { target: { value: "member" } });
    const ask = await screen.findByRole("dialog", { name: "Change your own role?" });
    fireEvent.click(within(ask).getByRole("button", { name: "Change role" }));
    // the refusal is said in the dialog that asked
    await within(ask).findByText(/at least one active owner/);
  });

  it("says in the dialog why someone cannot be removed", async () => {
    renderPortal("/t/t1/members", routes("owner", { bob: "active" }, { "DELETE /v1/tenants/t1/members/u2": problem(409, "conflict", "Bob runs a job that must end first") }));
    fireEvent.click(within(await row("Bob")).getByRole("button", { name: "Remove" }));
    const ask = await screen.findByRole("dialog", { name: "Remove Bob?" });
    fireEvent.click(within(ask).getByRole("button", { name: "Remove" }));
    const why = await within(ask).findByText(/runs a job that must end first/);
    expect(why.closest("[aria-live]")).toBeNull(); // the dialog's own words, not a message that goes by itself
  });

  it("is not offered to a member", async () => {
    renderPortal("/t/t1/members", routes("member", { bob: "active" }));
    await row("Bob");
    expect(screen.queryByRole("button", { name: "Manage" })).toBeNull();
  });
});
