// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const stats: Routes = {
  "GET /admin/v1/stats": {
    body: { tenants: { total: 3, active: 2, suspended: 1 }, users: { total: 12, active: 12 }, apps: { total: 1, items: [{ app: "notes", status: "active", tenants: 2 }] } },
  },
};

describe("the operator area", () => {
  it("shows an operator the installation's counts", async () => {
    renderPortal("/operator", { ...signedIn(null, true), ...stats });
    await screen.findByRole("heading", { level: 1, name: "Dashboard" });
    const orgs = await screen.findByRole("region", { name: "Organisations" });
    expect(orgs.textContent).toContain("3");
    expect(orgs.textContent).toContain("1 suspended");
    expect(screen.getByRole("region", { name: "Users" }).textContent).toContain("12");
    screen.getByRole("row", { name: /notes/ });
    screen.getByRole("link", { name: "Dashboard" });
    expect(screen.queryByRole("link", { name: "Members" })).toBeNull();
  });

  it("is not there for anyone else", async () => {
    const { calls } = renderPortal("/operator", { ...signedIn("owner"), ...stats });
    await screen.findByText("Page not found");
    expect(calls.some((c) => c.includes("/admin/v1/"))).toBe(false);
    fireEvent.click(await screen.findByRole("button", { name: /Acme/ }));
    screen.getByRole("dialog", { name: "Switch organisation" });
    expect(screen.queryByRole("button", { name: "Installation" })).toBeNull();
  });

  it("is first in an operator's switcher, which lists their own organisations only", async () => {
    const { calls } = renderPortal("/account", { ...signedIn("owner", true), ...stats });
    fireEvent.click(await screen.findByRole("button", { name: /Acme/ }));
    const popup = within(screen.getByRole("dialog", { name: "Switch organisation" }));
    const items = [popup.getAllByRole("button")[0]!, ...popup.getAllByRole("option")];
    expect(items.map((i) => i.textContent)).toEqual(["Installation", "Acmeowner"]);
    expect(calls).not.toContain("GET /v1/tenants");
    fireEvent.click(items[0]!);
    await screen.findByRole("heading", { level: 1, name: "Dashboard" });
  });

  it("names an organisation the operator does not belong to", async () => {
    renderPortal("/t/t1", signedIn(null, true));
    await screen.findByRole("button", { name: /Acme/ });
    screen.getByRole("link", { name: "Audit log" });
  });
});

const tenantRow = (slug: string, over: Record<string, unknown> = {}) => ({
  id: slug, slug, name: slug.toUpperCase(), kind: "company", status: "active", plan: null, data_mode_default: "shared", version: 1, member_count: 3, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z", ...over,
});

describe("the tenants table", () => {
  it("searches when typing pauses, filters by status and loads the next page", async () => {
    let page = 0;
    const { calls } = renderPortal("/operator/tenants", {
      ...signedIn(null, true),
      "GET /admin/v1/tenants": () => (page++ === 0 ? { body: { items: [tenantRow("alpha")], next_cursor: "YWxwaGE" } } : { body: { items: [tenantRow("beta", { status: "suspended" })] } }),
      "GET /v1/tenants/alpha": { body: tenantRow("alpha") },
    });
    await screen.findByRole("link", { name: "ALPHA" });
    fireEvent.click(screen.getByRole("button", { name: "Load more" }));
    await screen.findByRole("link", { name: "BETA" });
    screen.getByRole("link", { name: "ALPHA" });
    expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();
    const listed = () => calls.filter((c) => c.startsWith("GET /admin/v1/tenants"));
    expect(listed()).toEqual(["GET /admin/v1/tenants", "GET /admin/v1/tenants?cursor=YWxwaGE"]);

    const box = screen.getByLabelText("Search organisations");
    for (const value of ["a", "al", "alp"]) fireEvent.change(box, { target: { value } });
    await waitFor(() => expect(listed()).toContain("GET /admin/v1/tenants?q=alp"));
    expect(listed()).toHaveLength(3);
    fireEvent.change(screen.getByLabelText("Status"), { target: { value: "suspended" } });
    await waitFor(() => expect(listed()).toContain("GET /admin/v1/tenants?q=alp&status=suspended"));
  });

  it("links to the tenant's record", async () => {
    renderPortal("/operator/tenants", {
      ...signedIn(null, true),
      "GET /admin/v1/tenants": { body: { items: [tenantRow("alpha")] } },
      "GET /v1/tenants/alpha": { body: tenantRow("alpha") },
    });
    fireEvent.click(await screen.findByRole("link", { name: "ALPHA" }));
    await screen.findByRole("heading", { level: 1, name: "ALPHA" });
    expect(screen.queryByRole("note")).toBeNull(); // not a visit to the organisation's own pages
  });
});

const entitlements = {
  tenant_id: "alpha", plan: { id: "team", name: "Team" }, limits: { max_members: 3, apps: ["notes"] }, overrides: {},
  usage: { members: 3, workspaces: 1, agents: 0, apps: ["notes"], meters: [] },
};

describe("a tenant's record", () => {
  const routes = (record: () => { body: unknown }): Routes => ({
    ...signedIn(null, true),
    "GET /v1/tenants/alpha": record,
    "GET /v1/tenants/alpha/entitlements": { body: entitlements },
    "GET /v1/tenants/alpha/bindings": { body: { items: [{ id: "p1", app_id: "a1", service: "main", kind: "postgres", mode: "shared", manager: "platform", state: "ready", location_label: "eu-1", database_name: "notes", schema_name: null }] } },
    "GET /v1/apps": { body: { items: [{ id: "a1", slug: "notes" }] } },
  });

  it("shows usage against limits and placements, and never reads the tenant's own data", async () => {
    const { calls } = renderPortal("/operator/tenants/alpha", routes(() => ({ body: tenantRow("alpha") })));
    const members = await screen.findByRole("row", { name: /^Members/ });
    expect(members.textContent).toContain("at the limit");
    expect(screen.getByRole("row", { name: /^Workspaces/ }).textContent).toContain("no limit");
    expect((await screen.findByRole("row", { name: /ready/ })).textContent).toContain("eu-1 / notes");
    for (const private_ of ["/members", "/invitations", "/grants", "/workspaces", "/audit"]) {
      expect(calls.some((c) => c.includes(private_))).toBe(false);
    }
  });

  it("is suspended with a reason, which it then shows, and resumed", async () => {
    let record = tenantRow("alpha") as Record<string, unknown>;
    const change = (to: Record<string, unknown>) => () => {
      record = tenantRow("alpha", to);
      return { body: record };
    };
    const { calls } = renderPortal("/operator/tenants/alpha", {
      ...routes(() => ({ body: record })),
      "POST /admin/v1/tenants/alpha:suspend": change({ status: "suspended", status_reason: "unpaid invoice", version: 2 }),
      "POST /admin/v1/tenants/alpha:resume": change({ version: 3 }),
    });
    fireEvent.click(await screen.findByRole("button", { name: "Suspend" }));
    const confirm = screen.getByRole("button", { name: "Suspend organisation" });
    expect(confirm).toHaveProperty("disabled", true); // a reason is required
    fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "unpaid invoice" } });
    fireEvent.click(confirm);
    await screen.findByText("unpaid invoice");
    expect(screen.queryByRole("button", { name: "Suspend" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Resume" }));
    fireEvent.click(screen.getByRole("button", { name: "Resume organisation" }));
    await screen.findByRole("button", { name: "Suspend" });
    expect(screen.queryByText("unpaid invoice")).toBeNull();
    expect(calls).toContain("POST /admin/v1/tenants/alpha:resume");
  });
});

describe("an app's roles", () => {
  const routes: Routes = {
    ...signedIn("owner", true),
    "GET /v1/apps": { body: { items: [{ id: "a1", slug: "notes", name: "Notes", client_id: "notes", status: "active", version: 1, manifest: { slug: "notes", name: "Notes", default_role: "viewer", permissions: [{ name: "doc.read" }, { name: "doc.edit" }] } }] } },
    "GET /v1/apps/notes/roles": { body: { items: [{ name: "viewer", description: "", permissions: ["doc.read"], is_default: true, origin: "manifest", edited: false }] } },
    "GET /v1/tenants/t1/apps": { body: { items: [] } },
  };

  it("are changed in the operator area, without opening a tenant", async () => {
    let sent: unknown;
    const { calls } = renderPortal("/operator/apps", {
      ...routes,
      "POST /admin/v1/apps/notes/roles": (body) => {
        sent = body;
        return { status: 201, body: { name: "editor", description: "", permissions: ["doc.edit"] } };
      },
    });
    fireEvent.click(await screen.findByRole("link", { name: "Notes" }));
    fireEvent.click(await screen.findByRole("button", { name: "New role" }));
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "editor" } });
    fireEvent.click(screen.getByLabelText("doc.edit"));
    fireEvent.click(screen.getByRole("button", { name: "Create role" }));
    await screen.findByText("Role editor created");
    expect(sent).toEqual({ name: "editor", description: "", permissions: ["doc.edit"] });
    expect(calls.some((c) => c.includes("/v1/tenants/"))).toBe(false);
  });

  it("are read-only on a tenant's Roles page, for an operator too", async () => {
    renderPortal("/t/t1/roles", routes);
    await screen.findByText("viewer");
    const main = screen.getByRole("main");
    for (const name of ["New role", "Edit", "Delete"]) expect(within(main).queryByRole("button", { name })).toBeNull();
    within(main).getByRole("link", { name: "Edit roles under Installation" });
  });

  it("App access shows no API route to a tenant's admins", async () => {
    renderPortal("/t/t1/apps", { ...signedIn("owner"), "GET /v1/apps": { body: { items: [] } }, "GET /v1/tenants/t1/apps": { body: { items: [] } } });
    await screen.findByText("No apps registered");
    expect(screen.getByRole("main").textContent).not.toContain("/admin/v1");
  });
});

describe("plans", () => {
  // what the editor does not show must survive a save: a PUT replaces the whole plan
  const stored = {
    id: "gold", name: "Gold", data_mode_required: "database", data_mode_default: "database", dedicated: true,
    limits: { max_members: 10, max_agents: 2, apps: [], features: { sso: true }, meters: { "notes.runs": { limit: 5, period: "month" } }, postgres: { connection_limit: 20 }, seats_label: "gold" },
  };

  it("are listed, and editing one keeps everything the editor does not show", async () => {
    let sent: unknown;
    renderPortal("/operator/plans", {
      ...signedIn(null, true),
      "GET /admin/v1/plans": { body: { items: [stored] } },
      "PUT /admin/v1/plans/gold": (body) => {
        sent = body;
        return { body: stored };
      },
    });
    const row = await screen.findByRole("row", { name: /Gold/ });
    expect(row.textContent).toContain("dedicated server");
    fireEvent.click(within(row).getByRole("button", { name: "Edit Gold" }));
    const members = screen.getByLabelText("Max members");
    fireEvent.change(members, { target: { value: "lots" } });
    expect(screen.getByRole("button", { name: "Save" })).toHaveProperty("disabled", true);
    fireEvent.change(members, { target: { value: "1" } });
    fireEvent.change(screen.getByLabelText("Max agents"), { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByText("Plan Gold saved");
    const { max_agents: _, ...rest } = stored.limits;
    expect(sent).toEqual({ name: "Gold", data_mode_required: "database", data_mode_default: "database", dedicated: true, limits: { ...rest, max_members: 1 } });
  });

  it("do not replace an existing plan with a new one of the same id", async () => {
    const { calls } = renderPortal("/operator/plans", { ...signedIn(null, true), "GET /admin/v1/plans": { body: { items: [stored] } } });
    fireEvent.click(await screen.findByRole("button", { name: "New plan" }));
    fireEvent.change(screen.getByLabelText("Plan id"), { target: { value: "gold" } });
    fireEvent.click(screen.getByRole("button", { name: "Create plan" }));
    expect((await screen.findByRole("alert")).textContent).toContain("already a plan gold");
    expect(calls.some((c) => c.startsWith("PUT"))).toBe(false);
  });

  it("and a tenant's own limits are set on its record, keeping the other overrides", async () => {
    let sent: unknown;
    const e = { ...entitlements, overrides: { max_workspaces: 9, features: { byok: true } } };
    renderPortal("/operator/tenants/alpha", {
      ...signedIn(null, true),
      "GET /v1/tenants/alpha": { body: tenantRow("alpha", { plan: "team" }) },
      "GET /v1/tenants/alpha/entitlements": { body: e },
      "GET /admin/v1/plans": { body: { items: [{ ...stored, id: "team", name: "Team" }, stored] } },
      "PUT /admin/v1/tenants/alpha/plan": (body) => {
        sent = body;
        return { body: e };
      },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Change plan" }));
    await screen.findByRole("option", { name: "Gold" });
    fireEvent.change(screen.getByLabelText("Plan"), { target: { value: "gold" } });
    fireEvent.change(screen.getByLabelText("Max members"), { target: { value: "-1" } });
    fireEvent.change(screen.getByLabelText("Max invitations a day"), { target: { value: "500" } });
    fireEvent.change(screen.getByLabelText("Apps"), { target: { value: "list" } });
    fireEvent.change(screen.getByLabelText("App slugs"), { target: { value: "notes, devflow" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByText("Plan saved");
    expect(sent).toEqual({ plan: "gold", overrides: { max_workspaces: 9, features: { byok: true }, max_members: -1, max_invitations_per_day: 500, apps: ["notes", "devflow"] } });
  });
});

describe("creating a tenant for a customer", () => {
  const waiting = () => tenantRow("acme-corp", { name: "Acme Corp", awaiting_owner: true });
  const invitation = (email: string) => ({ id: "i1", email, tenant_role: "owner", app_roles: [], state: "pending", sent_count: 1, created_at: "2026-01-01T00:00:00Z", expires_at: "2026-01-08T00:00:00Z" });

  it("suggests the address name, sends the owner's email and plan, and shows the tenant waiting for its owner", async () => {
    let to = "owner@acme.test";
    const bodies: unknown[] = [];
    const { calls } = renderPortal("/operator/tenants", {
      ...signedIn(null, true),
      "GET /admin/v1/tenants": { body: { items: [] } },
      "GET /admin/v1/plans": { body: { items: [{ id: "team", name: "Team", data_mode_default: "shared", data_mode_required: null, dedicated: false, limits: {} }] } },
      "POST /v1/tenants": (init) => {
        bodies.push(init);
        return { status: 201, body: waiting() };
      },
      "GET /v1/tenants/acme-corp": () => ({ body: waiting() }),
      "GET /admin/v1/tenants/acme-corp/owner-invitation": () => ({ body: invitation(to) }),
      "POST /admin/v1/tenants/acme-corp/owner-invitation": (init) => {
        bodies.push(init);
        to = (init as { email?: string } | undefined)?.email ?? to;
        return { body: { ...invitation(to), accept_url: "http://matura.test/invitations/accept?token=abc" } };
      },
    });
    fireEvent.click(await screen.findByRole("button", { name: "New organisation" }));
    const create = screen.getByRole("button", { name: "Create organisation" });
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Acme Corp" } });
    expect(screen.getByLabelText("Address name")).toHaveProperty("value", "acme-corp");
    expect(create).toHaveProperty("disabled", true); // an owner is needed
    fireEvent.change(screen.getByLabelText("Owner's email"), { target: { value: "owner@acme.test" } });
    await screen.findByRole("option", { name: "Team" });
    fireEvent.change(screen.getByLabelText("Plan"), { target: { value: "team" } });
    fireEvent.click(create);

    const section = await screen.findByRole("region", { name: "Owner invitation" });
    await within(section).findByText("owner@acme.test");
    expect(bodies[0]).toEqual({ name: "Acme Corp", slug: "acme-corp", kind: "company", owner_email: "owner@acme.test", plan: "team" });

    fireEvent.click(within(section).getByRole("button", { name: "Resend" }));
    expect(await screen.findByLabelText("Invitation link")).toHaveProperty("value", "http://matura.test/invitations/accept?token=abc");
    expect(bodies[1]).toBeUndefined();
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    fireEvent.click(within(section).getByRole("button", { name: "Change address" }));
    fireEvent.change(screen.getByLabelText("Owner's email"), { target: { value: "other@acme.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Send invitation" }));
    await within(section).findByText("other@acme.test");
    expect(bodies[2]).toEqual({ email: "other@acme.test" });
    expect(calls.some((c) => c.includes("/v1/tenants/acme-corp/invitations"))).toBe(false);
  });

  it("shows the invitation's link once on the new tenant's page", async () => {
    const link = "http://matura.test/invitations/accept?token=first";
    const { router } = renderPortal("/operator/tenants", {
      ...signedIn(null, true),
      "GET /admin/v1/tenants": { body: { items: [] } },
      "GET /admin/v1/plans": { body: { items: [] } },
      "POST /v1/tenants": { status: 201, body: { ...waiting(), accept_url: link } },
      "GET /v1/tenants/acme-corp": () => ({ body: waiting() }),
      "GET /admin/v1/tenants/acme-corp/owner-invitation": { body: invitation("owner@acme.test") },
    });
    fireEvent.click(await screen.findByRole("button", { name: "New organisation" }));
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Acme Corp" } });
    fireEvent.change(screen.getByLabelText("Owner's email"), { target: { value: "owner@acme.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Create organisation" }));
    const dialog = await screen.findByRole("dialog", { name: "Invitation sent" });
    expect(within(dialog).getByLabelText("Invitation link")).toHaveProperty("value", link);
    expect(dialog.textContent).toContain("owner@acme.test");
    fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
    expect(screen.queryByLabelText("Invitation link")).toBeNull();
    // gone for good: coming back shows none
    await router.navigate({ to: "/operator/tenants" });
    await screen.findByRole("button", { name: "New organisation" });
    await router.navigate({ to: "/operator/tenants/$tenantId", params: { tenantId: "acme-corp" } });
    await within(await screen.findByRole("region", { name: "Owner invitation" })).findByText("owner@acme.test");
    expect(screen.queryByLabelText("Invitation link")).toBeNull();
  });

  it("asks for no invitation of a tenant that has an owner", async () => {
    const { calls } = renderPortal("/operator/tenants/alpha", { ...signedIn(null, true), "GET /v1/tenants/alpha": { body: tenantRow("alpha") } });
    await screen.findByRole("heading", { level: 1, name: "ALPHA" });
    expect(screen.queryByRole("region", { name: "Owner invitation" })).toBeNull();
    expect(calls.some((c) => c.includes("owner-invitation"))).toBe(false);
  });
});

describe("deleting a tenant", () => {
  it("needs the address name typed, sends the grace days, shows the purge date and restores", async () => {
    let record = tenantRow("alpha", { status: "suspended", status_reason: "unpaid", version: 4 }) as Record<string, unknown>;
    const change = (to: Record<string, unknown>) => () => {
      record = tenantRow("alpha", to);
      return { body: record };
    };
    const { calls } = renderPortal("/operator/tenants/alpha", {
      ...signedIn(null, true),
      "GET /v1/tenants/alpha": () => ({ body: record }),
      "DELETE /admin/v1/tenants/alpha": change({ status: "pending_deletion", status_reason: "closing", purge_after: "2027-03-15T12:00:00Z", version: 5 }),
      "POST /admin/v1/tenants/alpha:restore": change({ status: "suspended", status_reason: "unpaid", version: 6 }),
    });
    fireEvent.click(await screen.findByRole("button", { name: "Delete" }));
    const confirm = screen.getByRole("button", { name: "Delete organisation" });
    const slug = screen.getByLabelText("Type alpha to confirm");
    expect(confirm).toHaveProperty("disabled", true);
    fireEvent.change(slug, { target: { value: "alph" } });
    expect(confirm).toHaveProperty("disabled", true);
    fireEvent.change(slug, { target: { value: "alpha" } });
    expect(confirm).toHaveProperty("disabled", false);
    const days = screen.getByLabelText("Days until the purge");
    for (const bad of ["366", "-1", "1.5", "soon"]) {
      fireEvent.change(days, { target: { value: bad } });
      expect(confirm).toHaveProperty("disabled", true);
    }
    fireEvent.change(days, { target: { value: "14" } });
    fireEvent.change(screen.getByLabelText("Reason (optional)"), { target: { value: "closing" } });
    fireEvent.click(confirm);
    await screen.findByText("Purge date");
    screen.getByText(/Mar 15, 2027|15 Mar 2027/);
    expect(calls).toContain("DELETE /admin/v1/tenants/alpha?grace_days=14&reason=closing");
    expect(screen.queryByRole("button", { name: "Delete" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Restore" }));
    fireEvent.click(screen.getByRole("button", { name: "Restore organisation" }));
    await screen.findByRole("button", { name: "Resume" }); // suspended again, as before
    screen.getByText("unpaid");
    expect(screen.queryByText("Purge date")).toBeNull();
  });
});

describe("a member of a suspended organisation", () => {
  it("is told that it is suspended", async () => {
    const refused = problem(403, "tenant-suspended", "this organisation is suspended; contact the installation's operators");
    renderPortal("/t/t1", { ...signedIn("member"), "GET /v1/tenants/t1": refused });
    await screen.findByText("Organisation suspended");
  });
});

const access = (state: string, over: Record<string, unknown> = {}) => ({
  id: "s1", tenant_id: "t1", operator_id: "u1", operator_email: "ann@acme.test", reason: "ticket 7", duration_minutes: 60, state,
  requested_at: new Date().toISOString(), starts_at: state === "active" ? new Date().toISOString() : null,
  expires_at: state === "active" ? new Date(Date.now() + 3_600_000).toISOString() : null, uses: 0, ...over,
});

describe("support access, the operator's side", () => {
  const record = { id: "t1", slug: "acme", name: "Acme", kind: "company", status: "active", plan: null, data_mode_default: "shared", support_access: "approval", version: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" };
  const detail = (list: () => unknown[]): Routes => ({
    ...signedIn(null, true),
    "GET /v1/tenants/t1": { body: record },
    "GET /admin/v1/tenants/t1/support-access": () => ({ body: { items: list() } }),
  });

  it("offers no request where the organisation allows none", async () => {
    renderPortal("/operator/tenants/t1", { ...detail(() => []), "GET /v1/tenants/t1": { body: { ...record, support_access: "off" } } });
    const section = await screen.findByRole("region", { name: "Support access" });
    await within(section).findByText("This organisation does not allow support access.");
    expect(within(section).queryByRole("button")).toBeNull();
  });

  it("asks with a reason and a duration, and shows the request as pending", async () => {
    let items: unknown[] = [access("active", { operator_id: "another" })]; // someone else's access is not mine
    let sent = "";
    renderPortal("/operator/tenants/t1", {
      ...detail(() => items),
      "POST /admin/v1/tenants/t1/support-access": () => {
        items = [access("pending")];
        sent = "yes";
        return { status: 201, body: items[0] };
      },
    });
    const section = await screen.findByRole("region", { name: "Support access" });
    await within(section).findByText("none");
    expect(within(section).queryByRole("link", { name: "Open organisation" })).toBeNull();
    fireEvent.click(within(section).getByRole("button", { name: "Request support access" }));
    fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "ticket 7" } });
    fireEvent.change(screen.getByLabelText("For how long"), { target: { value: "120" } });
    fireEvent.click(screen.getByRole("button", { name: "Send request" }));
    await within(section).findByText("pending");
    within(section).getByRole("button", { name: "Withdraw request" });
    expect(sent).toBe("yes");
  });

  it("shows the server's reason when the organisation has turned it off", async () => {
    renderPortal("/operator/tenants/t1", {
      ...detail(() => []),
      "POST /admin/v1/tenants/t1/support-access": problem(403, "support-access-off", "this organisation does not allow support access"),
    });
    fireEvent.click(await screen.findByRole("button", { name: "Request support access" }));
    fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "ticket 7" } });
    fireEvent.click(screen.getByRole("button", { name: "Send request" }));
    expect((await screen.findByRole("alert")).textContent).toBe("This organisation does not allow support access.");
  });

  it("shows until when the access lasts, and End now closes the organisation's pages", async () => {
    let items = [access("active")];
    let open = true;
    renderPortal("/t/t1/members", {
      ...detail(() => items),
      "GET /v1/tenants/t1/members": () => (open ? { body: { items: [{ tenant_id: "t1", user_id: "u2", tenant_role: "owner", status: "active", joined_at: "2026-01-01T00:00:00Z", version: 1, updated_at: "2026-01-01T00:00:00Z", email: "olga@acme.test" }] } } : problem(403, "support-access-required", "operators see a tenant's admin views only with support access the tenant approved")),
      "GET /v1/tenants/t1/grants": { body: { items: [] } },
      "POST /admin/v1/tenants/t1/support-access/s1:end": () => {
        items = [access("ended")];
        open = false;
        return { body: items[0] };
      },
    });
    await screen.findByText(/Support access until .*, read-only/);
    await screen.findByText("olga@acme.test");
    const main = screen.getByRole("main");
    expect(within(main).getAllByRole("button").map((b) => b.textContent)).toEqual(["End now"]);
    fireEvent.click(within(main).getByRole("button", { name: "End now" }));
    await screen.findByText("Support access needed");
    expect(screen.queryByText("olga@acme.test")).toBeNull();
    expect(screen.getByRole("note").textContent).not.toContain("Support access until");
  });
});
