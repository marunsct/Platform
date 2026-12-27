// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The people and access pages show a change before the server answers, and take it back when the server refuses
// (docs/review/2026-11-29-portal-redesign.md §8.3).
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { grantsRoute, invitationsRoute, membersRoute, problem, renderPortal, signedIn, type Routes } from "../test/harness";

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
  "GET /v1/tenants/t1/grants": grantsRoute([held]),
  "GET /v1/tenants/t1/members": membersRoute([person("u2", "Bob")]),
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
      "GET /v1/tenants/t1/members": membersRoute([person("u2", "Bob")]),
      "GET /v1/tenants/t1/grants": grantsRoute([]),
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
    renderPortal("/t/t1/invitations", { ...signedIn("owner"), "GET /v1/tenants/t1/invitations": invitationsRoute([invitation]), "DELETE /v1/tenants/t1/invitations/i1": refused });
    press(await row(/bo@else.test/), "Revoke");
    confirm("Revoke");
    await told("Couldn't revoke");
    expect((await row(/bo@else.test/)).textContent).toContain("pending");
  });

  it("resending an invitation", async () => {
    renderPortal("/t/t1/invitations", { ...signedIn("owner"), "GET /v1/tenants/t1/invitations": invitationsRoute([invitation]), "POST /v1/tenants/t1/invitations/i1:resend": refused });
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
    // the dialog stays and says why
    const dialog = await screen.findByRole("dialog", { name: "Enable Notes" });
    press(dialog, "Enable");
    expect((await within(dialog).findByRole("alert")).textContent).toContain("the server said no");
    expect(within(card).queryByText("enabled")).toBeNull();
    press(dialog, "Cancel");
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
      "GET /v1/tenants/t1/grants": grantsRoute([]),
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
    fireEvent.click(await within(dialog).findByRole("option", { name: /Bob/ }));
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

  it("deactivating an agent, after asking", async () => {
    const { calls } = renderPortal("/t/t1/agents", { ...signedIn("owner"), "GET /v1/tenants/t1/agents": items(agent), "PATCH /v1/tenants/t1/agents/r1": refused });
    press(await row(/Robot/), "Deactivate");
    const asked = await screen.findByRole("dialog", { name: "Deactivate Robot?" });
    expect(calls.some((c) => c.startsWith("PATCH "))).toBe(false);
    press(asked, "Deactivate");
    await told("Couldn't change status");
    press(await row(/Robot/), "Deactivate");
  });
});

describe("filters in the address", () => {
  const members = { ...signedIn("owner"), "GET /v1/tenants/t1/members": membersRoute([person("u2", "Bob"), person("u3", "Cleo", "deactivated"), { ...person("u4", "Dee"), source: "signup" }]), "GET /v1/tenants/t1/grants": grantsRoute([]) };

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
    const { router } = renderPortal("/t/t1/invitations", { ...signedIn("owner"), "GET /v1/tenants/t1/invitations": invitationsRoute([invitation, { ...invitation, id: "i2", email: "cy@else.test", state: "revoked" }]) });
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
  const many = Array.from({ length: 2500 }, (_, i) => person(`p${String(i).padStart(4, "0")}`, `Person${i}`));
  const large = (over: Routes = {}): Routes => ({
    ...signedIn("owner"),
    "GET /v1/tenants/t1/members": membersRoute(many),
    "GET /v1/tenants/t1/grants": grantsRoute(many.map((m, i) => ({ ...held, id: `g${i}`, subject_id: m.user_id }))),
    "GET /v1/tenants/t1/members/p2400/sessions": items(),
    ...over,
  });
  const lists = (calls: string[]) => calls.filter((c) => c.includes("/members?"));

  it("is read a page at a time, with the roles of the people shown and nobody else's", async () => {
    const { calls } = renderPortal("/t/t1/members", large());
    await waitFor(async () => expect((await row(/Person49 /)).textContent).toContain("notes: editor"));
    expect(screen.getByText("50 of 2500 people")).toBeTruthy();
    expect(lists(calls)).toEqual(["GET /v1/tenants/t1/members?limit=50&count=true"]);
    fireEvent.click(screen.getByRole("button", { name: "Load more" }));
    await waitFor(async () => expect((await row(/Person99 /)).textContent).toContain("notes: editor"));
    expect(lists(calls)).toEqual(["GET /v1/tenants/t1/members?limit=50&count=true", "GET /v1/tenants/t1/members?limit=50&cursor=50"]);
    const grants = calls.filter((c) => c.includes("/grants?"));
    expect(grants).toHaveLength(2);
    expect(grants.map((c) => new URL(c.slice(4), "http://x").searchParams.get("user_id")!.split(",").length)).toEqual([50, 50]);
  });

  it("is searched by the server", async () => {
    const { calls } = renderPortal("/t/t1/members", large());
    await row(/Person0 /);
    fireEvent.change(screen.getByLabelText("Search members"), { target: { value: "person2400" } });
    await row(/Person2400/);
    expect(screen.queryByRole("row", { name: /Person0 / })).toBeNull();
    expect(lists(calls)).toEqual(["GET /v1/tenants/t1/members?limit=50&count=true", "GET /v1/tenants/t1/members?q=person2400&limit=50&count=true"]);
  });

  it("opens the member an address names, who is on no page read so far", async () => {
    const { calls } = renderPortal("/t/t1/members?member=p2400", large());
    await screen.findByRole("heading", { name: "Manage Person2400" });
    expect(lists(calls)).toEqual(["GET /v1/tenants/t1/members?limit=50&count=true", "GET /v1/tenants/t1/members?user_id=p2400&limit=100"]);
  });

  it("renders only the rows near the window once many are loaded", async () => {
    renderPortal("/t/t1/members", large({ "GET /v1/tenants/t1/members": items(...many.slice(0, 250)) }));
    await row(/Person0 /);
    const rows = screen.getAllByRole("row").length;
    expect(rows).toBeGreaterThan(5);
    expect(rows).toBeLessThan(100);
  });

  it("is not read by the home, App access, a hovered link or the palette", async () => {
    const home = renderPortal("/t/t1", large({
      "GET /v1/tenants/t1/entitlements": { body: { tenant_id: "t1", plan: null, limits: {}, overrides: null, usage: { members: 2500, workspaces: 0, agents: 0, apps: [], meters: [] } } },
      "GET /v1/tenants/t1/invitations": invitationsRoute(Array.from({ length: 800 }, (_, i) => ({ ...invitation, id: `i${i}`, state: i < 3 ? "pending" : "accepted" }))),
    }));
    await waitFor(() => expect(screen.getByRole("link", { name: /^Members 2500$/ })).toBeTruthy());
    await screen.findByRole("link", { name: /^Pending invitations 3$/ });
    expect(home.calls.filter((c) => c.includes("/members") || c.includes("/grants"))).toEqual([]);
    expect(home.calls.filter((c) => c.includes("/invitations")).every((c) => c.includes("limit=1&"))).toBe(true);
    fireEvent.keyDown(document.body, { key: "k", ctrlKey: true });
    fireEvent.change(await screen.findByRole("combobox"), { target: { value: "person2400" } });
    await screen.findByRole("option", { name: /Person2400/ });
    expect(lists(home.calls)).toEqual(["GET /v1/tenants/t1/members?q=person2400&limit=8"]);
  });
});

describe("the roles in a large app", () => {
  const many = Array.from({ length: 2500 }, (_, i) => person(`p${String(i).padStart(4, "0")}`, `Person${i}`));
  const large = (over: Routes = {}) => appRoutes({
    "GET /v1/tenants/t1/apps": items({ ...enabled, roles_granted: 2500 }),
    "GET /v1/tenants/t1/members": membersRoute(many),
    "GET /v1/tenants/t1/grants": grantsRoute(many.map((m, i) => ({ ...held, id: `g${i}`, subject_id: m.user_id }))),
    ...over,
  });

  it("are counted without being read, then read a page at a time once the app is opened", async () => {
    const { calls } = renderPortal("/t/t1/apps", large());
    await screen.findByText(/2500 roles granted/);
    expect(calls.filter((c) => /\/(members|grants)\?/.test(c))).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Details of Notes" }));
    await row(/Person49/);
    expect(screen.queryByRole("row", { name: /Person50/ })).toBeNull();
    expect(calls.filter((c) => c.includes("/grants?"))).toEqual(["GET /v1/tenants/t1/grants?app=notes&limit=50"]);
    expect(calls.filter((c) => c.includes("/members?"))).toHaveLength(1);
  });

  it("are given to a member the server finds", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/apps", large({ "POST /v1/tenants/t1/grants": (body) => (sent.push(body), { status: 201, body: { ...held, id: "new", subject_id: "p2400" } }) }));
    press(await screen.findByRole("region", { name: "Notes" }), "Grant role");
    const dialog = await screen.findByRole("dialog", { name: "Grant a role in Notes" });
    const member = within(dialog).getByRole("combobox", { name: "Member" });
    fireEvent.click(member);
    await within(dialog).findByText("The first 20: type to find others.");
    fireEvent.change(member, { target: { value: "person2400" } });
    fireEvent.click(await within(dialog).findByRole("option", { name: /Person2400/ }));
    // the field keeps saying who was chosen, whatever the search holds now
    await waitFor(() => expect((member as HTMLInputElement).value).toBe("Person2400"));
    await within(dialog).findByRole("option", { name: "editor" });
    fireEvent.change(within(dialog).getByLabelText("Role"), { target: { value: "editor" } });
    press(dialog, "Grant");
    await screen.findByText("Role granted");
    expect(sent).toEqual([{ app: "notes", user_id: "p2400", role: "editor" }]);
  });
});
