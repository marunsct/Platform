// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Linked services: what a tenant's admins see of their bindings, and the operators' instances and assignments.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const binding = (service: string, kind: string, over: Record<string, unknown> = {}) => ({
  id: service, tenant_id: "t1", app_id: "a1", service, kind, mode: "shared", manager: "platform", state: "ready",
  location_label: null, database_name: null, schema_name: null, ...over,
});
const apps = { body: { items: [{ id: "a1", slug: "notes", name: "Notes", client_id: "notes", status: "active", version: 1, manifest: { slug: "notes", name: "Notes", default_role: "viewer" } }] } };

/** The open dialog with this heading. */
const dialog = (title: string) => within(screen.getByRole("heading", { name: title }).closest("dialog")!);

const tenantRoutes = (role: "owner" | "member"): Routes => ({
  ...signedIn(role),
  "GET /v1/apps": apps,
  "GET /v1/tenants/t1/apps": { body: { items: [{ app: "notes", status: "enabled", placement: { mode: "shared", manager: "platform", state: "ready" } }] } },
  "GET /v1/tenants/t1/grants": { body: { items: [] } },
  "GET /v1/tenants/t1/members": { body: { items: [] } },
  "GET /v1/tenants/t1/workspaces": { body: { items: [] } },
  "GET /v1/tenants/t1/bindings": {
    body: { items: [binding("main", "postgres", { database_name: "notes_shared", location_label: "notes_shared" }), binding("queue", "valkey", { state: "provisioned", key_prefix: "notes:queue:t1:" })] },
  },
});

describe("an organisation's admins", () => {
  it("see each service of an enabled app, its state and where it is", async () => {
    renderPortal("/t/t1/apps", tenantRoutes("owner"));
    const services = within(await screen.findByRole("region", { name: "Services of Notes" }));
    expect(services.getByRole("row", { name: /^main/ }).textContent).toMatch(/platformnotes_shared$/); // not said twice
    expect(services.getByRole("row", { name: /^queue/ }).textContent).toMatch(/valkey.*provisioned.*shared.*notes:queue:t1:/);
  });

  it("are the only members shown them", async () => {
    const { calls } = renderPortal("/t/t1/apps", tenantRoutes("member"));
    await screen.findByText("Notes");
    await screen.findByText(/No one holds a role here yet/);
    expect(screen.queryByRole("region", { name: "Services of Notes" })).toBeNull();
    expect(calls.some((c) => c.includes("/bindings"))).toBe(false);
  });
});

const instance = (name: string, over: Record<string, unknown> = {}) => ({
  id: name, kind: "valkey", name, host: `${name}.internal`, port: 6379, admin_user: "matura", sslmode: "verify-full", region: "eu", dedicated: false, status: "active", ...over,
});

describe("an operator", () => {
  it("registers an instance, tests it, drains it and is told why it cannot be removed", async () => {
    let list = [instance("eu-1")];
    let sent: unknown;
    const { calls } = renderPortal("/operator/services", {
      ...signedIn(null, true),
      "GET /admin/v1/service-instances": () => ({ body: { items: list } }),
      "POST /admin/v1/service-instances": (body) => {
        sent = body;
        list = [...list, instance("eu-2")];
        return { status: 201, body: instance("eu-2") };
      },
      "POST /admin/v1/service-instances/eu-1/test": { body: { ok: false, kind: "valkey", error: "valkey has no ACL file" } },
      "PATCH /admin/v1/service-instances/eu-1": () => {
        list = [instance("eu-1", { status: "draining" })];
        return { body: list[0] };
      },
      "DELETE /admin/v1/service-instances/eu-1": problem(422, "invalid", "bindings use the instance"),
    });
    const row = within(await screen.findByRole("row", { name: /eu-1/ }));
    fireEvent.click(row.getByRole("button", { name: "Test" }));
    await screen.findByText("valkey has no ACL file");
    fireEvent.click(row.getByRole("button", { name: "Drain" }));
    await screen.findByText("draining");
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    fireEvent.click(dialog("Remove eu-1?").getByRole("button", { name: "Remove" }));
    await screen.findByText("bindings use the instance");

    fireEvent.click(screen.getByRole("button", { name: "Register instance" }));
    const form = dialog("Register an instance");
    const submit = form.getByRole("button", { name: "Register" });
    expect(submit).toHaveProperty("disabled", true);
    for (const [label, value] of [["Name", "eu-2"], ["Host", "eu-2.internal"], ["Admin user", "matura"], ["Admin password", "s3cret"]] as const) {
      fireEvent.change(form.getByLabelText(label), { target: { value } });
    }
    fireEvent.click(submit);
    await screen.findByRole("row", { name: /eu-2/ });
    expect(sent).toEqual({ kind: "valkey", name: "eu-2", host: "eu-2.internal", admin_user: "matura", admin_password: "s3cret", sslmode: "verify-full", region: "", dedicated: false });
    expect(calls).toContain("PATCH /admin/v1/service-instances/eu-1");
  });

  it("sees a tenant's bindings with their failures and assigns a dedicated instance", async () => {
    let waiting: Record<string, unknown> = { state: "requested", dedicated: true, instance_id: null, error: "waiting for an operator to assign an instance", mode: "tenant" };
    let sent: unknown;
    renderPortal("/operator/tenants/t1", {
      ...signedIn(null, true),
      "GET /v1/apps": apps,
      "GET /v1/tenants/t1/entitlements": { body: { tenant_id: "t1", plan: null, limits: {}, overrides: {}, usage: { members: 1, workspaces: 1, agents: 0, apps: [], meters: [] } } },
      "GET /v1/tenants/t1/bindings": () => ({ body: { items: [binding("main", "postgres", { drift: "the database is open to PUBLIC" }), binding("queue", "valkey", waiting)] } }),
      "GET /admin/v1/service-instances": { body: { items: [instance("shared-1"), instance("own-1", { dedicated: true }), instance("pg-own", { kind: "postgres", dedicated: true })] } },
      "PUT /admin/v1/tenants/t1/apps/notes/bindings/queue/instance": (body) => {
        sent = body;
        waiting = { ...waiting, instance_id: "own-1", error: null };
        return { body: binding("queue", "valkey", waiting) };
      },
    });
    const section = within(await screen.findByRole("region", { name: "Data placements" }));
    expect((await section.findByRole("row", { name: /main \(postgres\)/ })).textContent).toContain("Drift: the database is open to PUBLIC");
    await section.findByText("waiting for an operator to assign an instance");
    fireEvent.click(section.getByRole("button", { name: "Assign instance" }));
    const assign = dialog("Assign an instance to notes, service queue");
    const select = assign.getByLabelText("Dedicated instance");
    await assign.findByRole("option", { name: "own-1" });
    expect(within(select).getAllByRole("option").map((o) => o.textContent)).toEqual(["Choose an instance…", "own-1"]);
    fireEvent.change(select, { target: { value: "own-1" } });
    fireEvent.click(assign.getByRole("button", { name: "Assign" }));
    await waitFor(() => expect(section.queryByRole("button", { name: "Assign instance" })).toBeNull());
    expect(sent).toEqual({ instance_id: "own-1" });
  });
});
