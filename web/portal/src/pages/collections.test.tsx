// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Role collections and access only through roles (docs/review/2026-11-30-portals-roles-linking.md §2.6): the list and
// one collection, a member's access, the invite, link and mapping forms, the notice and the review.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { grantsRoute, invitationsRoute, membersRoute, problem, renderPortal, signedIn, type Role, type Routes } from "../test/harness";
import { reviewRows } from "../app/AccessReview";
import { changeWords } from "./Collection";

const items = (...list: unknown[]) => ({ body: { items: list } });
const base = { client_id: "x", status: "active", version: 1 };
const notes = { ...base, id: "a1", slug: "notes", name: "Notes", manifest: { slug: "notes", name: "Notes", default_role: "viewer", owner_role: "admin" } };
const wiki = { ...base, id: "a2", slug: "wiki", name: "Wiki", manifest: { slug: "wiki", name: "Wiki", default_role: "reader", tenancy: { workspace_scoped: true } } };
const role = (app: string, name: string, permissions: string[] = []) => ({ app, name, description: null, permissions, is_default: false, origin: "manifest", edited: false, version: 1 });
const enabled = (app: string, id: string) => ({ tenant_id: "t1", app_id: id, app, status: "enabled", version: 1 });
const analyst = { id: "c1", tenant_id: "t1", name: "Analyst", description: "Reads and reviews", on_join: false, state: "ready", items: [{ app: "notes", role: "viewer", workspace_id: null, full_access: false }], people: 12, groups: 1, version: 3, created_at: "2026-11-01T00:00:00Z" };
const boss = { ...analyst, id: "c2", name: "Boss", description: "", on_join: false, state: "applying", items: [{ app: "notes", role: "admin", full_access: true }], people: 1, groups: 0 };
const person = (user_id: string, name: string, tenant_role = "member", joined_at = "2026-01-01T00:00:00Z") => ({ tenant_id: "t1", user_id, tenant_role, status: "active", joined_at, email: `${name.toLowerCase()}@acme.test`, display_name: name, version: 1 });
const grant = (id: string, user: string, name: string, earlier_rule?: "default" | "admin", sources: unknown[] = [{ kind: "direct" }]) => ({ id, tenant_id: "t1", app_id: "a1", app: "notes", workspace_id: null, subject_type: "user", subject_id: user, role: name, status: "active", version: 1, sources, earlier_rule });

const routes = (who: Role, over: Routes = {}): Routes => ({
  ...signedIn(who),
  "GET /v1/apps": items(notes, wiki),
  "GET /v1/apps/notes/roles": items(role("notes", "viewer"), role("notes", "admin", ["*"])),
  "GET /v1/apps/wiki/roles": items(role("wiki", "reader")),
  "GET /v1/tenants/t1/apps": items(enabled("notes", "a1"), enabled("wiki", "a2")),
  "GET /v1/tenants/t1/workspaces": items(),
  "GET /v1/tenants/t1/role-collections": items(analyst, boss),
  "GET /v1/tenants/t1/role-collections/c1": { body: analyst },
  "GET /v1/tenants/t1/members": membersRoute([person("u1", "Ann", "owner"), person("u2", "Bob")]),
  "GET /v1/tenants/t1/grants": grantsRoute([]),
  "GET /v1/tenants/t1/invitations": invitationsRoute([]),
  "GET /v1/tenants/t1/signup-links": { body: { allowed: true, unverified_allowed: false, max_uses: 100, items: [] } },
  "GET /v1/tenants/t1/support-access": items(),
  "GET /v1/tenants/t1/scim/group-mappings": items(),
  ...over,
});

const sent: unknown[] = [];
const keep = (status: number, body: unknown) => (b?: unknown) => {
  sent.push(b);
  return { status, body };
};
const row = (name: RegExp) => screen.findByRole("row", { name });
const dialog = (name: string | RegExp) => screen.findByRole("dialog", { name });
const press = (inside: HTMLElement, name: string | RegExp) => fireEvent.click(within(inside).getByRole("button", { name }));
const choose = async (inside: HTMLElement, field: string, option: RegExp) => {
  fireEvent.click(await within(inside).findByRole("combobox", { name: field }));
  fireEvent.click(within(inside).getByRole("option", { name: option }));
};

beforeEach(() => {
  localStorage.clear();
  sent.length = 0;
});

describe("role collections", () => {
  it("lists them with their counts and marks", async () => {
    renderPortal("/t/t1/collections", routes("admin"));
    const first = await row(/Analyst/);
    expect(first.textContent).toContain("Reads and reviews");
    expect(first.textContent).toContain("12");
    expect((await row(/Boss/)).textContent).toContain("applying");
    expect(within(first).getByRole("link", { name: "Analyst" }).getAttribute("href")).toBe("/portal/t/t1/collections/c1");
  });

  it("is for owners and admins", async () => {
    const { calls } = renderPortal("/t/t1/collections", routes("member"));
    await screen.findByText("You need admin access");
    expect(calls.filter((c) => c.includes("role-collections"))).toEqual([]);
  });

  it("names the collection in the way to it", async () => {
    renderPortal("/t/t1/collections/c1", routes("owner"));
    const trail = await screen.findByRole("navigation", { name: "Breadcrumb" });
    await waitFor(() => expect(trail.textContent).toContain("Analyst"));
    expect(within(trail).getByRole("link", { name: "Role collections" }).getAttribute("href")).toBe("/portal/t/t1/collections");
  });

  it("makes one and opens it", async () => {
    const made = { ...analyst, id: "c9", name: "Writer", items: [], people: 0, groups: 0 };
    const { router } = renderPortal("/t/t1/collections", routes("owner", {
      "GET /v1/tenants/t1/role-collections": items(),
      "POST /v1/tenants/t1/role-collections": keep(201, made),
      "GET /v1/tenants/t1/role-collections/c9": { body: made },
    }));
    await screen.findByText("No collections yet");
    fireEvent.click(screen.getAllByRole("button", { name: "New collection" })[0]!);
    const d = await dialog("New collection");
    fireEvent.change(within(d).getByLabelText("Name"), { target: { value: "Writer" } });
    press(d, "Create");
    await screen.findByRole("heading", { level: 1, name: "Writer" });
    expect(sent).toEqual([{ name: "Writer", description: "" }]);
    expect(router.state.location.pathname).toContain("/t/t1/collections/c9");
  });

  it("says what a change of roles does before saving it, with the version", async () => {
    renderPortal("/t/t1/collections/c1", routes("owner", { "PATCH /v1/tenants/t1/role-collections/c1": keep(200, { ...analyst, version: 4, items: [{ app: "wiki", role: "reader" }] }) }));
    const n = await screen.findByRole("group", { name: "Notes" });
    expect(await within(n).findByText("full access")).toBeTruthy();
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).toBeNull();
    fireEvent.click(within(n).getByRole("checkbox", { name: "viewer" }));
    fireEvent.click(await within(screen.getByRole("group", { name: "Wiki" })).findByRole("checkbox", { name: "reader" }));
    expect(screen.getByRole("combobox", { name: "In, for reader in Wiki" })).toBeTruthy();
    const bar = screen.getByRole("region", { name: "Unsaved changes" });
    expect(bar.textContent).toContain("Adds reader in Wiki for 12 people; removes viewer in Notes for 12 people.");
    press(bar, "Save");
    await waitFor(() => expect(sent).toEqual([{ items: [{ app: "wiki", role: "reader" }] }]));
    await waitFor(() => expect(screen.queryByRole("region", { name: "Unsaved changes" })).toBeNull());
  });

  it("removes people by hand, not those who hold it through a group", async () => {
    const held = (id: string, name: string, source: string, through?: string) => ({ id, collection_id: "c1", subject: "user", user_id: name, display_name: name, source, ...(through ? { group: through, through_group: true } : {}), created_at: "2026-11-01T00:00:00Z" });
    const { calls } = renderPortal("/t/t1/collections/c1?tab=people", routes("owner", {
      // everyone who holds it through one group has that group's assignment id
      "GET /v1/tenants/t1/role-collections/c1/assignments": items(held("x1", "Bob", "invitation"), held("x2", "Cy", "directory", "analysts"), held("x2", "Di", "directory", "analysts")),
      "DELETE /v1/tenants/t1/role-collections/c1/assignments/x1": { status: 204 },
    }));
    expect((await row(/Cy/)).textContent).toContain("group (analysts)");
    for (const name of ["Cy", "Di"]) {
      const through = within(await row(new RegExp(name)));
      expect(through.queryByRole("button", { name: `Remove ${name}` })).toBeNull();
      expect(through.queryByRole("checkbox")).toBeNull();
    }
    expect((await row(/Bob/)).textContent).toContain("invitation");
    press(await row(/Bob/), "Remove Bob");
    press(await dialog("Remove Bob?"), "Remove");
    await waitFor(() => expect(calls).toContain("DELETE /v1/tenants/t1/role-collections/c1/assignments/x1"));
  });

  it("adds the people found by typing, in one request", async () => {
    renderPortal("/t/t1/collections/c1?tab=people", routes("owner", {
      "GET /v1/tenants/t1/role-collections/c1/assignments": items(),
      "POST /v1/tenants/t1/role-collections/c1/assignments:bulk": keep(200, { assigned: 2, already: 0 }),
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Add people" }));
    const d = await dialog("Add people to Analyst");
    const find = within(d).getByRole("combobox", { name: "Find a person" });
    for (const name of ["bob@", "ann"]) {
      fireEvent.change(find, { target: { value: name } });
      fireEvent.click(await within(d).findByRole("option", { name: new RegExp(name, "i") }));
    }
    expect(within(d).getByRole("list", { name: "Chosen: people" }).textContent).toBe("BobAnn");
    press(d, "Add");
    await screen.findByText("2 people added");
    expect(sent).toEqual([{ user_ids: ["u2", "u1"] }]);
  });

  it("adds everyone in one request; a refusal leaves the choice as it is", async () => {
    const many = Array.from({ length: 2500 }, (_, i) => person(`p${i}`, `Person${i}`));
    let refuse = true;
    const { calls } = renderPortal("/t/t1/collections/c1?tab=people", routes("owner", {
      "GET /v1/tenants/t1/members": membersRoute(many),
      "GET /v1/tenants/t1/role-collections/c1/assignments": items(),
      "POST /v1/tenants/t1/role-collections/c1/assignments:bulk": (b) => {
        sent.push(b);
        return refuse ? problem(503, "unavailable", "try again in a moment") : { status: 202, body: { assigned: 2499, already: 1 } };
      },
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Add people" }));
    const d = await dialog("Add people to Analyst");
    fireEvent.click(await within(d).findByRole("button", { name: "Choose all members (2500)" }));
    press(d, "Add");
    await within(d).findByText(/try again in a moment/i);
    expect(d.textContent).toContain("Every active member: 2500 people");
    refuse = false;
    press(d, "Add");
    await screen.findByText("2499 people added");
    expect(sent).toEqual([{ all_members: true }, { all_members: true }]);
    expect(calls.filter((c) => c.includes("/members?"))).toHaveLength(1);
  });

  it("adds a directory group", async () => {
    renderPortal("/t/t1/collections/c1?tab=groups", routes("owner", {
      "GET /v1/tenants/t1/role-collections/c1/assignments": items(),
      "POST /v1/tenants/t1/role-collections/c1/assignments": keep(201, {}),
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Add group" }));
    const d = await dialog("Add a directory group");
    fireEvent.change(within(d).getByLabelText("Group name"), { target: { value: " analysts " } });
    press(d, "Add");
    await waitFor(() => expect(sent).toEqual([{ group: "analysts" }]));
  });

  it("shows what uses it and turns everyone who joins on", async () => {
    renderPortal("/t/t1/collections/c1?tab=used", routes("owner", {
      "GET /v1/tenants/t1/invitations": invitationsRoute([{ id: "i1", email: "bo@else.test", state: "pending", collections: ["c1"] }, { id: "i2", email: "old@else.test", state: "accepted", collections: ["c1"] }]),
      "PATCH /v1/tenants/t1/role-collections/c1": keep(200, { ...analyst, on_join: true, version: 4 }),
    }));
    await screen.findByRole("link", { name: "Invitation to bo@else.test" });
    expect(screen.queryByText(/old@else.test/)).toBeNull();
    fireEvent.click(screen.getByRole("switch", { name: "Give to everyone who joins" }));
    await waitFor(() => expect(sent).toEqual([{ on_join: true }]));
  });

  it("says who loses what before deleting, and why it cannot", async () => {
    renderPortal("/t/t1/collections/c1", routes("owner", { "DELETE /v1/tenants/t1/role-collections/c1": problem(409, "conflict", "a pending invitation names it") }));
    fireEvent.click(await screen.findByRole("button", { name: "More actions for Analyst" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Delete" }));
    const d = await dialog("Delete Analyst?");
    expect(d.textContent).toContain("12 people lose the roles it gave that nothing else gives them: viewer in Notes.");
    press(d, "Delete");
    await screen.findByText(/pending invitation names it/);
  });

  it("puts a change in words", () => {
    expect(changeWords([], [{ app: "n", role: "r" }], 1, (i) => `${i.role} in ${i.app}`)).toBe("adds r in n for 1 person");
  });
});

describe("a member's access", () => {
  const access = {
    user_id: "u2",
    collections: [{ id: "c1", name: "Analyst", assignment_id: "x1" }],
    apps: [{ app: "notes", name: "Notes", roles: [
      { role: "viewer", workspace_id: null, grant_id: "g1", sources: [{ kind: "collection", collection_id: "c1", collection: "Analyst" }] },
      { role: "editor", workspace_id: null, grant_id: "g2", sources: [{ kind: "direct" }] },
    ] }],
  };
  const open = (over: Routes) => renderPortal("/t/t1/members?member=u2", routes("owner", { "GET /v1/tenants/t1/members/u2/sessions": items(), ...over }));
  const section = () => screen.findByRole("region", { name: "Access to apps" });

  it("shows where each role comes from; only roles given by hand are removed", async () => {
    const { calls } = open({ "GET /v1/tenants/t1/members/u2/access": { body: access }, "DELETE /v1/tenants/t1/grants/g2": { status: 204 } });
    const s = await section();
    await within(s).findByRole("group", { name: "Notes" });
    expect(s.textContent).toContain("collection (Analyst)");
    expect(s.textContent).toContain("by hand");
    expect(within(s).queryByRole("button", { name: "Remove viewer in Notes" })).toBeNull();
    press(s, "Remove editor in Notes");
    press(await dialog("Revoke this role?"), "Revoke");
    await waitFor(() => expect(calls).toContain("DELETE /v1/tenants/t1/grants/g2"));
    expect(screen.getByRole("heading", { name: "Manage Bob" })).toBeTruthy();
  });

  it("takes a collection away and gives another", async () => {
    const { calls } = open({
      "GET /v1/tenants/t1/members/u2/access": { body: access },
      "DELETE /v1/tenants/t1/role-collections/c1/assignments/x1": { status: 204 },
      "POST /v1/tenants/t1/role-collections/c2/assignments": keep(201, {}),
    });
    const s = await section();
    await choose(s, "Add a collection", /Boss/);
    press(s, "Add");
    await waitFor(() => expect(sent).toEqual([{ user_id: "u2" }]));
    press(s, "Remove collection Analyst");
    press(await dialog("Remove Analyst from Bob?"), "Remove");
    await waitFor(() => expect(calls).toContain("DELETE /v1/tenants/t1/role-collections/c1/assignments/x1"));
  });

  it("warns of none, and gives a role with the suggested one chosen", async () => {
    open({ "GET /v1/tenants/t1/members/u2/access": { body: { user_id: "u2", collections: [], apps: [] } }, "POST /v1/tenants/t1/grants": keep(201, {}) });
    const s = await section();
    await within(s).findByText("No access to any app");
    press(s, "Give a role");
    const d = await dialog("Give Bob a role");
    await within(d).findByRole("option", { name: "Notes" });
    fireEvent.change(within(d).getByLabelText("App"), { target: { value: "notes" } });
    await waitFor(() => expect((within(d).getByLabelText("Role") as HTMLSelectElement).value).toBe("viewer"));
    press(d, "Grant");
    await waitFor(() => expect(sent).toEqual([{ app: "notes", user_id: "u2", role: "viewer" }]));
  });

  it("is counted in the members table", async () => {
    renderPortal("/t/t1/members", routes("owner", { "GET /v1/tenants/t1/members": items(person("u1", "Ann", "owner"), person("u2", "Bob")) }));
    // an owner holds the owner role of every enabled app that has one
    await waitFor(async () => expect((await row(/Ann/)).textContent).toContain("1 app"));
    expect((await row(/Bob/)).textContent).toContain("none");
  });
});

describe("naming collections", () => {
  const warning = "This person will be a member with no access to any app.";

  it("an invitation warns when it gives nothing, and sends what is chosen", async () => {
    renderPortal("/t/t1/invitations?invite=true", routes("admin", { "POST /v1/tenants/t1/invitations": keep(201, { id: "i1", email: "cy@else.test", app_roles: [] }) }));
    const d = await dialog("Invite someone");
    expect(await within(d).findByText(warning)).toBeTruthy();
    await choose(d, "Add a collection", /Analyst/);
    expect(within(d).queryByText(warning)).toBeNull();
    fireEvent.change(within(d).getByLabelText("Email"), { target: { value: "cy@else.test" } });
    press(d, "Send invitation");
    await waitFor(() => expect(sent).toEqual([{ email: "cy@else.test", tenant_role: "member", app_roles: [], collections: ["c1"], delivery: "link" }]));
  });

  it("a sign-up link offers no collection with full access, and gives nothing by default", async () => {
    renderPortal("/t/t1/invitations", routes("admin", { "POST /v1/tenants/t1/signup-links": keep(201, { id: "l1", url: "https://x" }) }));
    fireEvent.click(await screen.findByRole("button", { name: "Turn on" }));
    const d = await dialog("New sign-up link");
    await within(d).findByText(warning);
    fireEvent.click(within(d).getByRole("combobox", { name: "Add a collection" }));
    expect(within(d).queryByRole("option", { name: /Boss/ })).toBeNull();
    fireEvent.click(within(d).getByRole("option", { name: /Analyst/ }));
    fireEvent.change(within(d).getByLabelText("Label"), { target: { value: "Demo" } });
    press(d, "Make link");
    await waitFor(() => expect(sent).toMatchObject([{ collections: ["c1"], grant_defaults: false, app_roles: [] }]));
  });

  it("a directory group can be mapped to a collection", async () => {
    renderPortal("/t/t1/scim", routes("admin", { "POST /v1/tenants/t1/scim/group-mappings": keep(201, {}) }));
    fireEvent.click(await screen.findByRole("button", { name: "New mapping" }));
    const d = await dialog("Map a group to a role");
    fireEvent.change(within(d).getByLabelText("Group name"), { target: { value: "analysts" } });
    fireEvent.change(await within(d).findByLabelText("Give"), { target: { value: "collection" } });
    await choose(d, "Collection", /Analyst/);
    press(d, "Add");
    await waitFor(() => expect(sent).toEqual([{ group: "analysts", collection_id: "c1" }]));
  });
});

describe("the change to access only through roles", () => {
  const tenant = { ...(signedIn("owner")["GET /v1/tenants/t1"] as { body: object }).body, access: { changed_at: "2026-06-01T00:00:00Z", admins_granted: 1, to_review: 2, reviewed_at: null } };
  const members = membersRoute([person("u1", "Ann", "owner"), person("u2", "Bob"), person("u3", "Dee", "admin"), person("u4", "New", "member", "2026-07-01T00:00:00Z")]);
  const grants = grantsRoute([grant("g1", "u2", "viewer", "default"), grant("g2", "u3", "admin", "admin"), grant("g3", "u4", "viewer"), grant("g4", "u1", "viewer", undefined, [{ kind: "collection" }])]);
  const over: Routes = { "GET /v1/tenants/t1": { body: tenant }, "GET /v1/tenants/t1/members": members, "GET /v1/tenants/t1/grants": grants };

  it("is on the overview until dismissed", async () => {
    renderPortal("/t/t1", routes("owner", over));
    const link = await screen.findByRole("link", { name: "How access to apps works has changed" });
    expect(link.getAttribute("href")).toBe("/portal/t/t1/apps?review=defaults");
  });

  it.each([
    ["kept", { to_review: 0, reviewed_at: "2026-06-02T00:00:00Z" }],
    ["revoked", { to_review: 0 }],
  ])("is gone from the overview once everything was %s", async (_how, now) => {
    const reviewed = { ...tenant, access: { ...tenant.access, ...now } };
    const { calls } = renderPortal("/t/t1", routes("owner", { ...over, "GET /v1/tenants/t1": { body: reviewed }, "GET /v1/tenants/t1/invitations": invitationsRoute([{ id: "i1", state: "pending", expires_at: new Date(Date.now() + 3_600_000).toISOString() }]) }));
    await screen.findByRole("link", { name: "1 invitation expires within two days" });
    await waitFor(() => expect(calls).toContain("GET /v1/tenants/t1"));
    expect(screen.queryByRole("link", { name: "How access to apps works has changed" })).toBeNull();
  });

  it("revokes what is selected, after asking", async () => {
    renderPortal("/t/t1/apps?review=defaults", routes("owner", { ...over, "POST /v1/tenants/t1/grants:revoke": keep(200, { revoked: ["g1"], refused: [] }) }));
    const auto = await screen.findByRole("table", { name: "Probably given automatically" });
    expect(auto.textContent).toContain("Bob");
    expect(auto.textContent).not.toContain("New");
    expect(auto.textContent).not.toContain("Ann");
    expect(screen.getByRole("table", { name: "Admins who were given their role explicitly" }).textContent).toContain("Dee");
    fireEvent.click(within(auto).getByRole("checkbox", { name: "Select Bob, viewer in Notes" }));
    fireEvent.click(screen.getAllByRole("button", { name: "Revoke selected" })[0]!);
    press(await dialog("Revoke 1 role?"), "Revoke");
    await waitFor(() => expect(sent).toEqual([{ ids: ["g1"] }]));
  });

  it("reads each list a page at a time, with the people it names", async () => {
    const many = Array.from({ length: 120 }, (_, i) => person(`p${i}`, `Person${i}`));
    const { calls } = renderPortal("/t/t1/apps?review=defaults", routes("owner", {
      ...over,
      "GET /v1/tenants/t1/members": membersRoute(many),
      "GET /v1/tenants/t1/grants": grantsRoute(many.map((m, i) => grant(`g${i}`, m.user_id, "viewer", "default"))),
    }));
    const auto = await screen.findByRole("table", { name: "Probably given automatically" });
    expect(within(auto).getAllByRole("checkbox")).toHaveLength(50);
    expect(screen.getByText("Select the 50 shown")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Load more" }));
    await waitFor(() => expect(within(auto).getAllByRole("checkbox")).toHaveLength(100));
    expect(calls.filter((c) => c.includes("/grants?"))).toEqual([
      "GET /v1/tenants/t1/grants?earlier_rule=default&limit=50",
      "GET /v1/tenants/t1/grants?earlier_rule=admin&limit=50",
      "GET /v1/tenants/t1/grants?earlier_rule=default&limit=50&cursor=50",
    ]);
    const asked = calls.filter((c) => c.includes("/members?"));
    expect(asked).toHaveLength(2);
    expect(asked.every((c) => c.includes("user_id=") && c.endsWith("&limit=100"))).toBe(true);
  });

  it("keeps all through the server, which revokes nothing", async () => {
    let current: unknown = tenant;
    const { calls } = renderPortal("/t/t1/apps?review=defaults", routes("admin", {
      ...over,
      "GET /v1/tenants/t1": () => ({ body: current }),
      "POST /v1/tenants/t1/access:keep": () => {
        const access = { ...tenant.access, to_review: 0, reviewed_at: "2026-06-02T00:00:00Z" };
        current = { ...tenant, access };
        return { body: access };
      },
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Keep all" }));
    await screen.findByText("Kept: nothing was revoked");
    await screen.findByText(/These roles were kept on/);
    expect(screen.queryByRole("button", { name: "Keep all" })).toBeNull();
    expect(calls.filter((c) => c.startsWith("POST"))).toEqual(["POST /v1/tenants/t1/access:keep"]);
  });

  it("lists what the server marks, each in its list, and nothing a collection gives", () => {
    const rows = reviewRows(
      [grant("g1", "u3", "viewer", "default"), grant("g2", "u3", "admin", "admin"), grant("g3", "u3", "viewer"), grant("g4", "u3", "viewer", "default", [{ kind: "directory" }])] as never,
      [person("u3", "Dee", "admin")] as never,
      [notes] as never,
    );
    expect([rows.automatic.map((r) => r.grant.id), rows.admins.map((r) => r.grant.id)]).toEqual([["g1"], ["g2"]]);
  });
});
