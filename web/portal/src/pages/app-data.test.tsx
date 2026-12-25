// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// What an app holds of an organisation's data and who deletes it, on the organisation's apps page (ADR 0012 §9).
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const app = { id: "a1", slug: "agentcanvas", name: "AgentCanvas", client_id: "agentcanvas", status: "active", version: 1, manifest: { slug: "agentcanvas", name: "AgentCanvas", default_role: "viewer" } };
const binding = { id: "b1", tenant_id: "t1", app_id: "a1", service: "main", kind: "postgres", mode: "shared", manager: "app", state: "ready", location_label: "kept by the app", database_name: null, schema_name: null };

const routes = (data: Routes[string], over: Routes = {}): Routes => ({
  ...signedIn("owner"),
  "GET /v1/apps": { body: { items: [app] } },
  "GET /v1/tenants/t1/apps": { body: { items: [{ app: "agentcanvas", status: "enabled", placement: { mode: "shared", manager: "app", state: "ready" } }] } },
  "GET /v1/tenants/t1/grants": { body: { items: [] } },
  "GET /v1/tenants/t1/members": { body: { items: [] } },
  "GET /v1/tenants/t1/workspaces": { body: { items: [] } },
  "GET /v1/tenants/t1/bindings": { body: { items: [binding] } },
  "GET /v1/tenants/t1/apps/agentcanvas/data": data,
  ...over,
});

describe("what an app holds", () => {
  it("says who deletes, whether Matura counts, what is kept and what stays outside", async () => {
    renderPortal("/t/t1/apps", routes({
      body: {
        app: "agentcanvas",
        declared: true,
        services: [
          {
            service: "main",
            delete_by: "agent",
            tables: 67,
            checked: true,
            files: ["workspaces"],
            kept: [{ table: "public.organization", reason: "the organisation's row stays as a tombstone that proves the deletion" }],
            last_check: { run_id: "r1", kind: "check", result: "verified", runner: "matura", finished_at: "2026-12-20T10:00:00Z", counted: 0, kept: 2, remaining: 0, tables_with_rows: 0 },
          },
        ],
        outside: [
          { what: "Traces sent to the tracing tool a project chose", who: "customer" },
          { what: "Database dumps and archives of the project folders", who: "operator" },
        ],
      },
    }));
    const lines = within(await screen.findByRole("region", { name: "What AgentCanvas holds" }));
    expect(lines.getByText(/keeps this organisation's records in 67 tables of its own database. Matura's agent beside the app deletes them when the organisation is deleted, after the grace period/)).toBeTruthy();
    expect(lines.getByText(/Matura counts the rows afterwards and keeps a report. Last counted: Counted: nothing is left./)).toBeTruthy();
    expect(lines.getByText(/Deleted by Matura's agent: workspaces/)).toBeTruthy();
    expect(lines.getByText(/Kept: organization: the organisation's row stays as a tombstone/)).toBeTruthy();
    const outside = lines.getByRole("list", { name: "Not deleted by us" });
    expect(outside.textContent).toContain("yours to delete in your own tools");
    expect(outside.textContent).toContain("the operator's backups, which expire");
    expect(lines.queryByText(/postgres|host|password/i)).toBeNull();
  });

  it("says that Matura cannot check an app that has no login registered, and what an app that declared nothing means", async () => {
    renderPortal("/t/t1/apps", routes({ body: { app: "agentcanvas", declared: true, services: [{ service: "main", delete_by: "app", tables: 3, checked: false, last_check: null }], outside: [] } }));
    const lines = within(await screen.findByRole("region", { name: "What AgentCanvas holds" }));
    expect(lines.getByText(/It deletes them itself/)).toBeTruthy();
    expect(lines.getByText("Matura cannot check this app's database: the deletion is the app maker's statement.")).toBeTruthy();
  });

  it("says that an app has not declared what it holds", async () => {
    renderPortal("/t/t1/apps", routes({ body: { app: "agentcanvas", declared: false, services: [], outside: [] } }));
    const lines = within(await screen.findByRole("region", { name: "What AgentCanvas holds" }));
    expect(lines.getByText("This app has not told Matura what it stores, so Matura does not count, export or delete its data. The app's maker can say how that is done.")).toBeTruthy();
  });

  it("says how the app joins Matura, and that a gateway or sign-in only is protected at the door only", async () => {
    renderPortal(
      "/t/t1/apps",
      routes({
        body: {
          app: "agentcanvas",
          declared: false,
          services: [],
          outside: [],
          integration: {
            profile: "gateway",
            label: "Gateway",
            line: "Only signed-in members who hold a role in the app reach it.",
            needs: "The app must be reachable only through the gateway.",
            door_only: true,
            caveat: "Protected at the door only: keeping organisations' records apart inside the app is the app's own work.",
          },
        },
      }),
    );
    const panel = within(await screen.findByRole("region", { name: "How AgentCanvas joins Matura" }));
    expect(panel.getByText("Gateway")).toBeTruthy();
    expect(panel.getByText(/Protected at the door only/)).toBeTruthy();
  });

  it("shows nothing, and no error, when the lines cannot be read", async () => {
    renderPortal("/t/t1/apps", routes(problem(404, "not-found", "not found")));
    await screen.findByRole("region", { name: "Services of AgentCanvas" });
    expect(screen.queryByRole("region", { name: "What AgentCanvas holds" })).toBeNull();
  });

  it("says how the app keeps organisations apart, with the date, what fell back and what is not covered", async () => {
    renderPortal("/t/t1/apps", routes({
      body: {
        app: "agentcanvas",
        declared: true,
        services: [],
        outside: [],
        isolation: {
          level: "database_enforced",
          label: "Database-enforced",
          line: "The database itself refuses another organisation's rows for signed-in requests. Checked regularly; last on 2 Dec 2026.",
          short: "Database-enforced, checked 2 Dec 2026",
          checked_at: "2026-12-02T09:00:00Z",
          probes: false,
          database: true,
          notes: ["The test of the app from outside is not counted: it was made on 1 Oct 2026, more than 30 days ago."],
          not_covered: ["Public routes that need no sign-in", "Table shares, which the app's own code protects (public links)"],
        },
      },
    }));
    const iso = within(await screen.findByRole("region", { name: "How AgentCanvas keeps organisations apart" }));
    expect(iso.getByText("Database-enforced")).toBeTruthy();
    expect(iso.getByText(/Checked regularly; last on 2 Dec 2026/)).toBeTruthy();
    expect(iso.getByRole("list", { name: "Evidence that does not count" }).textContent).toMatch(/more than 30 days ago/);
    const open = iso.getByRole("list", { name: "Not covered by this level" });
    expect(open.textContent).toContain("Public routes that need no sign-in");
    expect(open.textContent).toContain("public links");
    // nothing an operator keeps to themselves
    expect(iso.queryByText(/sha256|build|kit/i)).toBeNull();
  });

  it("lists nothing as not covered by a level that an app does not have, and does for the lowest one", async () => {
    const isolation = { level: "not_declared", label: "Not declared", line: "Ask its maker.", short: "Not declared", checked_at: null, probes: false, database: false, notes: [], not_covered: ["Everything inside the app"] };
    const body = { app: "agentcanvas", declared: false, services: [], outside: [], isolation };
    const { unmount } = renderPortal("/t/t1/apps", routes({ body }));
    const panel = { name: "How AgentCanvas keeps organisations apart" };
    const none = within(await screen.findByRole("region", panel));
    expect(none.getByText("Not declared")).toBeTruthy();
    expect(none.getByText("Ask its maker.")).toBeTruthy();
    expect(none.queryByText("Not covered by this level")).toBeNull();
    expect(none.queryByText("Everything inside the app")).toBeNull();
    unmount();
    renderPortal("/t/t1/apps", routes({ body: { ...body, isolation: { ...isolation, level: "door_only", label: "Door only" } } }));
    const door = within(await screen.findByRole("region", panel));
    expect(door.getByRole("list", { name: "Not covered by this level" }).textContent).toContain("Everything inside the app");
  });

  it("puts its headings one level under the app's own heading, without skipping one", async () => {
    renderPortal("/t/t1/apps", routes({
      body: {
        app: "agentcanvas",
        declared: false,
        services: [],
        outside: [],
        isolation: { level: "database_enforced", label: "Database-enforced", line: "x", short: "x", checked_at: "2026-12-02T09:00:00Z", probes: false, database: true, notes: [], not_covered: [] },
      },
    }));
    const region = within(await screen.findByRole("region", { name: "What AgentCanvas holds" }));
    expect(region.getByRole("heading", { level: 3, name: "How AgentCanvas keeps organisations apart" })).toBeTruthy();
    expect(region.getByRole("heading", { level: 3, name: "What AgentCanvas holds and who deletes it" })).toBeTruthy();
    expect(screen.getByRole("heading", { level: 2, name: "AgentCanvas" })).toBeTruthy();
    expect(region.queryByRole("heading", { level: 4 })).toBeNull();
  });

  it("shows no level when the server sent none", async () => {
    renderPortal("/t/t1/apps", routes({ body: { app: "agentcanvas", declared: false, services: [], outside: [] } }));
    await screen.findByRole("region", { name: "What AgentCanvas holds" });
    expect(screen.queryByRole("region", { name: /keeps organisations apart/ })).toBeNull();
  });
});

describe("downloading an app's data", () => {
  const held = { body: { app: "agentcanvas", declared: true, services: [{ service: "main", delete_by: "matura", tables: 3, checked: true, last_check: null }], outside: [] } };
  const path = "POST /v1/tenants/t1/apps/agentcanvas/data-export";
  const press = async () => {
    const lines = within(await screen.findByRole("region", { name: "What AgentCanvas holds" }));
    fireEvent.click(lines.getByRole("button", { name: "Download this data" }));
    return lines;
  };

  it("saves the zip", async () => {
    const saved: string[] = [];
    URL.createObjectURL = vi.fn(() => "blob:x");
    URL.revokeObjectURL = vi.fn();
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
      saved.push(this.download);
    });
    let sent: unknown;
    renderPortal("/t/t1/apps", routes(held, { [path]: (body) => ((sent = body), { raw: "PK", headers: { "Content-Type": "application/zip", "Matura-Export-Unproven-Tables": "2" } }) }));
    const lines = await press();
    await waitFor(() => expect(saved).toEqual(["agentcanvas-acme-data.zip"]));
    click.mockRestore();
    expect(sent).toEqual({ service: "main" });
    // what the file does not prove is said beside the button
    expect((await lines.findByRole("status")).textContent).toContain("2 tables could not be shown to be readable");
  });

  it.each([
    ["export-unapproved", 409, "An operator has to approve this app's data map first"],
    ["export-unavailable", 409, "Downloading this app's data is not set up"],
    ["export-unproven", 502, "Matura could not prove that it can read your organisation's rows"],
    ["export-too-large", 413, "too large for one download"],
    ["export-failed", 502, "could not be read just now"],
  ])("says what %s means and what to do", async (code, status, words) => {
    renderPortal("/t/t1/apps", routes(held, { [path]: problem(status, code, "server words") }));
    const lines = await press();
    const alert = await lines.findByRole("alert");
    expect(alert.textContent).toContain(words);
    expect(alert.textContent).toContain("Nothing was downloaded");
  });

  it("says when the app holds nothing, and when that is not certain", async () => {
    let unproven: string[] = [];
    renderPortal("/t/t1/apps", routes(held, { [path]: () => ({ body: { empty: true, detail: "x", manifest: { unproven_tables: unproven } }, headers: { "Content-Type": "application/json" } }) }));
    const lines = await press();
    await waitFor(() => expect(lines.getByRole("status").textContent).toContain("AgentCanvas holds no rows of your organisation"));
    unproven = ["public.note"];
    await press();
    await waitFor(() => expect(lines.getByRole("status").textContent).toContain("not certain"));
  });

  it("leads to the app's own export", async () => {
    renderPortal("/t/t1/apps", routes(held, { [path]: { body: { link: "https://canvas.test/export" }, headers: { "Content-Type": "application/json" } } }));
    const lines = await press();
    expect((await lines.findByRole("link", { name: "Open AgentCanvas's export" })).getAttribute("href")).toBe("https://canvas.test/export");
  });

  it("is offered to owners only", async () => {
    renderPortal("/t/t1/apps", routes(held, signedIn("admin")));
    await screen.findByRole("region", { name: "What AgentCanvas holds" });
    expect(screen.queryByRole("button", { name: "Download this data" })).toBeNull();
  });
});
