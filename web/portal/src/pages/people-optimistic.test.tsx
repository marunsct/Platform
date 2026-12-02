// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The people and access pages show a change before the server answers, and take it back when the server refuses
// (docs/review/2026-11-29-portal-redesign.md §8.3).
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const refused = problem(422, "invalid", "the server said no");
const items = (...list: unknown[]) => ({ body: { items: list } });
const row = (name: RegExp) => screen.findByRole("row", { name });
const press = (inside: HTMLElement, name: string) => fireEvent.click(within(inside).getByRole("button", { name }));
const confirm = (label: string) => fireEvent.click(screen.getAllByRole("button", { name: label }).at(-1)!);
/** The error toast with the server's words. */
const told = async (title: string | RegExp) => {
  const toast = (await screen.findByText(title)).closest('[role="alert"]')!;
  expect(toast.textContent).toContain("he server said no");
};

const person = (user_id: string, name: string, status = "active") => ({ tenant_id: "t1", user_id, tenant_role: "member", status, joined_at: "2026-01-01T00:00:00Z", email: `${name.toLowerCase()}@acme.test`, display_name: name, version: 1 });
const invitation = { id: "i1", tenant_id: "t1", email: "bo@else.test", tenant_role: "member", app_roles: [], state: "pending", sent_count: 1, deliver_to: null, created_at: "2026-01-01T00:00:00Z", expires_at: "2027-01-08T00:00:00Z" };
const notes = { id: "a1", slug: "notes", name: "Notes", client_id: "notes", status: "active", version: 1, manifest: { slug: "notes", name: "Notes", default_role: "viewer" } };
const enabled = { tenant_id: "t1", app_id: "a1", app: "notes", status: "enabled", version: 1 };
const held = { id: "g1", tenant_id: "t1", app_id: "a1", app: "notes", workspace_id: null, subject_type: "user", subject_id: "u2", role: "editor", status: "active", version: 1 };
const workspace = { id: "w1", tenant_id: "t1", name: "Marketing", status: "active", is_default: false, version: 1, updated_at: "2026-01-01T00:00:00Z" };
const agent = { id: "r1", name: "Robot", kind: "agent", client_id: "agent-r1", status: "active", expires_at: null, secret_rotated_at: "2026-01-01T00:00:00Z", version: 1, grants: [] };

const appRoutes = (over: Routes = {}): Routes => ({
  ...signedIn("owner"),
  "GET /v1/apps": items(notes),
  "GET /v1/apps/notes/roles": items({ app: "notes", name: "editor", description: null, permissions: [], is_default: false, origin: "manifest", edited: false, version: 1 }),
  "GET /v1/tenants/t1/apps": items(enabled),
  "GET /v1/tenants/t1/grants": items(held),
  "GET /v1/tenants/t1/members": items(person("u2", "Bob")),
  "GET /v1/tenants/t1/workspaces": items(),
  "GET /v1/tenants/t1/bindings": items(),
  "GET /v1/tenants/t1/launcher": items(),
  ...over,
});

beforeEach(() => localStorage.clear());

describe("a refused change is taken back", () => {
  it("deactivating a member", async () => {
    renderPortal("/t/t1/members?member=u2", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/members": items(person("u2", "Bob")),
      "GET /v1/tenants/t1/grants": items(),
      "GET /v1/tenants/t1/members/u2/sessions": items(),
      "PATCH /v1/tenants/t1/members/u2": refused,
    });
    // the address opens the member's panel
    await screen.findByRole("heading", { name: "Manage Bob" });
    fireEvent.click(screen.getByRole("button", { name: "Deactivate" }));
    confirm("Deactivate");
    await told("Couldn't deactivate Bob");
    expect(screen.getByText("Active in this organisation.")).toBeTruthy();
  });

  it("revoking an invitation", async () => {
    renderPortal("/t/t1/invitations", { ...signedIn("owner"), "GET /v1/tenants/t1/invitations": items(invitation), "DELETE /v1/tenants/t1/invitations/i1": refused });
    press(await row(/bo@else.test/), "Revoke");
    confirm("Revoke");
    await told("Couldn't revoke");
    expect((await row(/bo@else.test/)).textContent).toContain("pending");
  });

  it("resending an invitation", async () => {
    renderPortal("/t/t1/invitations", { ...signedIn("owner"), "GET /v1/tenants/t1/invitations": items(invitation), "POST /v1/tenants/t1/invitations/i1:resend": refused });
    press(await row(/bo@else.test/), "Resend");
    await told("Couldn't resend");
    expect((await row(/bo@else.test/)).textContent).toContain("sent 1×");
  });

  it("disabling an app", async () => {
    renderPortal("/t/t1/apps", appRoutes({ "DELETE /v1/tenants/t1/apps/notes": refused }));
    const card = await screen.findByRole("region", { name: "Notes" });
    press(card, "Disable");
    confirm("Disable");
    await told("Couldn't disable Notes");
    await waitFor(() => expect(within(card).getByRole("button", { name: "Disable" })).toBeTruthy());
  });

  it("enabling an app", async () => {
    renderPortal("/t/t1/apps", appRoutes({ "GET /v1/tenants/t1/apps": items(), "PUT /v1/tenants/t1/apps/notes": refused }));
    const card = await screen.findByRole("region", { name: "Notes" });
    press(card, "Enable");
    await told("Couldn't enable Notes");
    await waitFor(() => expect(within(card).getByRole("button", { name: "Enable" })).toBeTruthy());
  });

  it("revoking a role", async () => {
    renderPortal("/t/t1/apps", appRoutes({ "DELETE /v1/tenants/t1/grants/g1": refused }));
    press(await row(/Bob/), "Revoke");
    confirm("Revoke");
    await told("Couldn't revoke the role");
    expect((await row(/Bob/)).textContent).toContain("editor");
  });

  it("granting a role", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/apps", appRoutes({
      "GET /v1/tenants/t1/grants": items(),
      "POST /v1/tenants/t1/grants": (body) => {
        sent.push(body);
        return refused;
      },
    }));
    press(await screen.findByRole("region", { name: "Notes" }), "Grant role");
    const dialog = await screen.findByRole("dialog", { name: "Grant a role in Notes" });
    // the member is found by typing
    const member = within(dialog).getByRole("combobox", { name: "Member" });
    fireEvent.change(member, { target: { value: "bob@" } });
    fireEvent.click(within(dialog).getByRole("option", { name: /Bob/ }));
    await within(dialog).findByRole("option", { name: "editor" });
    fireEvent.change(within(dialog).getByLabelText("Role"), { target: { value: "editor" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    await told("Couldn't grant the role");
    expect(sent).toEqual([{ app: "notes", user_id: "u2", role: "editor" }]);
    expect(screen.queryByRole("row", { name: /Bob/ })).toBeNull();
  });

  it("creating a workspace", async () => {
    renderPortal("/t/t1/workspaces", { ...signedIn("owner"), "GET /v1/tenants/t1/workspaces": items(workspace), "POST /v1/tenants/t1/workspaces": refused });
    await row(/Marketing/);
    fireEvent.click(screen.getByRole("button", { name: "New workspace" }));
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Sales" } });
    fireEvent.click(screen.getByRole("button", { name: "Create" }));
    await told("Couldn't create the workspace Sales");
    expect(screen.queryByRole("row", { name: /Sales/ })).toBeNull();
    await row(/Marketing/);
  });

  it("renaming a workspace", async () => {
    renderPortal("/t/t1/workspaces", { ...signedIn("owner"), "GET /v1/tenants/t1/workspaces": items(workspace), "PATCH /v1/tenants/t1/workspaces/w1": refused });
    press(await row(/Marketing/), "Rename");
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Sales" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await told("Couldn't rename Marketing");
    await row(/Marketing/);
    expect(screen.queryByRole("row", { name: /Sales/ })).toBeNull();
  });

  it("deactivating an agent", async () => {
    renderPortal("/t/t1/agents", { ...signedIn("owner"), "GET /v1/tenants/t1/agents": items(agent), "PATCH /v1/tenants/t1/agents/r1": refused });
    press(await row(/Robot/), "Deactivate");
    await told("Couldn't change status");
    press(await row(/Robot/), "Deactivate");
  });
});

describe("filters in the address", () => {
  const members = { ...signedIn("owner"), "GET /v1/tenants/t1/members": items(person("u2", "Bob"), person("u3", "Cleo", "deactivated"), { ...person("u4", "Dee"), source: "signup" }), "GET /v1/tenants/t1/grants": items() };

  it("filter the members as the address says, and change it", async () => {
    const { router } = renderPortal("/t/t1/members?status=deactivated", members);
    await row(/Cleo/);
    expect(screen.queryByRole("row", { name: /Bob/ })).toBeNull();
    fireEvent.change(screen.getByRole("combobox", { name: "Status" }), { target: { value: "" } });
    await row(/Bob/);
    fireEvent.click(screen.getByRole("checkbox", { name: "Only people who joined by sign-up link" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ source: "signup" }));
    await row(/Dee/);
    expect(screen.queryByRole("row", { name: /Bob/ })).toBeNull();
  });

  it("offer a member no choice list", async () => {
    renderPortal("/t/t1/members", { ...members, ...signedIn("member") });
    await row(/Bob/);
    expect(screen.queryByRole("combobox")).toBeNull();
  });

  it("show someone who cannot be managed to read", async () => {
    renderPortal("/t/t1/members?member=u2", { ...members, ...signedIn("member") });
    const panel = await screen.findByRole("dialog", { name: "Bob" });
    expect(panel.textContent).toContain("member");
    expect(within(panel).queryByRole("button", { name: "Deactivate" })).toBeNull();
  });

  it("pick the invitations of one state", async () => {
    const { router } = renderPortal("/t/t1/invitations", { ...signedIn("owner"), "GET /v1/tenants/t1/invitations": items(invitation, { ...invitation, id: "i2", email: "cy@else.test", state: "revoked" }) });
    await row(/cy@else.test/);
    fireEvent.click(screen.getByRole("button", { name: /^Pending/ }));
    await waitFor(() => expect(screen.queryByRole("row", { name: /cy@else.test/ })).toBeNull());
    expect(router.state.location.search).toEqual({ state: "pending" });
  });

  it("keep which apps are open", async () => {
    const { router } = renderPortal("/t/t1/apps", appRoutes());
    const toggle = await screen.findByRole("button", { name: "Details of Notes" });
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    fireEvent.click(toggle);
    await waitFor(() => expect(router.state.location.search).toEqual({ open: "-" }));
    expect(screen.queryByRole("row", { name: /Bob/ })).toBeNull();
  });
});

describe("a long member list", () => {
  it("renders only the rows near the window", async () => {
    const many = Array.from({ length: 250 }, (_, i) => person(`p${i}`, `Person${i}`));
    renderPortal("/t/t1/members", { ...signedIn("owner"), "GET /v1/tenants/t1/members": items(...many), "GET /v1/tenants/t1/grants": items() });
    await row(/Person0 /);
    const rows = screen.getAllByRole("row").length;
    expect(rows).toBeGreaterThan(5);
    expect(rows).toBeLessThan(100);
  });
});
