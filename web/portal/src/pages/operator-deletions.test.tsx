// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Organisations that are being deleted: what each waits for, and an operator's word that an app's data is gone.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const tenant = { id: "t9", slug: "demo", name: "Demo", kind: "company", status: "deleting", plan: null, data_mode_default: "shared", version: 3, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-11-20T00:00:00Z", member_count: 2 };
const since = new Date(Date.now() - 3 * 86_400_000).toISOString();
const binding = (service: string, over: Record<string, unknown> = {}) => ({
  id: service, tenant_id: "t9", app_id: "a1", service, kind: "postgres", mode: "shared", manager: "app", state: "retiring",
  location_label: "kept by the app", database_name: null, schema_name: null,
  waiting_for: "app", waiting: "the organisation is being deleted: the app has not confirmed that it deleted this organisation's data (POST :deleted)", waiting_since: since, ...over,
});
const apps = { body: { items: [{ id: "a1", slug: "agentcanvas", name: "AgentCanvas", client_id: "agentcanvas", status: "active", version: 1, manifest: { slug: "agentcanvas", name: "AgentCanvas", default_role: "viewer" } }] } };

const routes = (over: Routes = {}): Routes => ({
  ...signedIn(null, true),
  "GET /admin/v1/tenants": { body: { items: [tenant] } },
  "GET /v1/apps": apps,
  "GET /v1/tenants/t9/bindings": { body: { items: [binding("main")] } },
  ...over,
});

describe("the operator's page of deletions", () => {
  it("lists what each organisation waits for, who must act and since when", async () => {
    renderPortal("/operator/deletions", routes());
    const row = within(await screen.findByRole("row", { name: /AgentCanvas/ }));
    expect(row.getByText(/main \(postgres\), managed by the app/)).toBeTruthy();
    expect(row.getByText("the app")).toBeTruthy();
    expect(row.getByText(/has not confirmed that it deleted/)).toBeTruthy();
    expect(row.getByText(/3 days ago/)).toBeTruthy();
    // named regions and tables, so that a screen reader can reach each organisation and its services
    expect(screen.getByRole("region", { name: "Deletion of Demo" })).toBeTruthy();
    expect(screen.getByRole("table", { name: "Services of Demo" })).toBeTruthy();
  });

  it("says so when nothing is being deleted", async () => {
    renderPortal("/operator/deletions", routes({ "GET /admin/v1/tenants": { body: { items: [] } } }));
    await screen.findByText("No organisation is waiting to be deleted");
  });

  it("confirms that the data is gone only after a dialog that says what it does, and shows a refusal", async () => {
    let refuse = true;
    let confirmed = 0;
    const { calls } = renderPortal("/operator/deletions", routes({
      "POST /admin/v1/tenants/t9/apps/agentcanvas/bindings/main:data-deleted": () => {
        if (refuse) return problem(409, "conflict", "the tenant is active");
        confirmed++;
        return { body: binding("main", { state: "deleted", waiting_for: undefined, waiting: undefined }) };
      },
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Confirm data is gone" }));
    expect(calls.some((c) => c.includes("data-deleted"))).toBe(false); // the button alone does nothing
    const dialog = within(screen.getByRole("heading", { name: /Confirm that AgentCanvas no longer holds data of Demo/ }).closest("dialog")!);
    expect(dialog.getByText(/Matura cannot check this/)).toBeTruthy();
    expect(dialog.getByText(/Your name is recorded in the organisation's and the installation's audit logs/)).toBeTruthy();
    fireEvent.click(dialog.getByRole("button", { name: "I confirm the data is gone" }));
    await screen.findByText("the tenant is active");
    refuse = false;
    fireEvent.click(dialog.getByRole("button", { name: "I confirm the data is gone" }));
    await waitFor(() => expect(confirmed).toBe(1));
    await waitFor(() => expect(screen.queryByRole("heading", { name: /Confirm that AgentCanvas/ })).toBeNull());
  });

  it("offers no confirmation for a service that is not waiting for its data to be deleted", async () => {
    renderPortal("/operator/deletions", routes({
      "GET /v1/tenants/t9/bindings": { body: { items: [binding("main", { manager: "platform", state: "deleted", waiting_for: undefined, waiting: undefined, waiting_since: undefined })] } },
    }));
    await screen.findByRole("row", { name: /AgentCanvas/ });
    expect(screen.queryByRole("button", { name: "Confirm data is gone" })).toBeNull();
  });
});

describe("Matura's own count, next to each binding", () => {
  const held = (over: Record<string, unknown> = {}) =>
    binding("main", {
      error: "data held (rows): Matura counted 6 rows still held in 2 tables after the app's claim; see the report",
      waiting: "the app said it deleted this organisation's data, but Matura's count disagrees: Matura counted 6 rows still held in 2 tables after the app's claim; see the report. The app must delete the rest; an operator who knows the data is gone can override the hold",
      data_check: { run_id: "r1", kind: "check", result: "rows_remain", runner: "matura", finished_at: new Date(Date.now() - 600_000).toISOString(), counted: 6, kept: 0, remaining: 6, tables_with_rows: 2 },
      ...over,
    });

  it("shows what was counted, and that a deletion is held", async () => {
    renderPortal("/operator/deletions", routes({ "GET /v1/tenants/t9/bindings": { body: { items: [held()] } } }));
    const row = within(await screen.findByRole("row", { name: /AgentCanvas/ }));
    expect(row.getByText("rows remain")).toBeTruthy();
    expect(row.getByText(/6 rows remain in 2 tables/)).toBeTruthy();
    expect(row.getByText(/Matura's count disagrees/)).toBeTruthy();
  });

  it("says when nothing was counted, and when everything was", async () => {
    renderPortal("/operator/deletions", routes({
      "GET /v1/tenants/t9/bindings": { body: { items: [binding("main"), binding("logs", { data_check: { run_id: "r2", kind: "check", result: "verified", runner: "matura", finished_at: since, counted: 0, kept: 0, remaining: 0, tables_with_rows: 0 } })] } },
    }));
    await screen.findAllByRole("row", { name: /AgentCanvas/ });
    expect(screen.getByText("not checked")).toBeTruthy();
    expect(screen.getByText("Counted: nothing is left.", { exact: false })).toBeTruthy();
  });

  it("refuses the plain word while rows are counted, and gives it on purpose with a reason and a typed name", async () => {
    const bodies: unknown[] = [];
    renderPortal("/operator/deletions", routes({
      "GET /v1/tenants/t9/bindings": { body: { items: [held()] } },
      "POST /admin/v1/tenants/t9/apps/agentcanvas/bindings/main:data-deleted": (body) => {
        bodies.push(body);
        if (!body) return problem(409, "data-held", "the deletion is held: the latest check (rows_remain) counted 6 rows in 2 tables");
        return { body: binding("main", { state: "deleted", waiting_for: undefined, waiting: undefined }) };
      },
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Confirm data is gone" }));
    const dialog = within(screen.getByRole("heading", { name: /Confirm that AgentCanvas no longer holds data of Demo/ }).closest("dialog")!);
    fireEvent.click(dialog.getByRole("button", { name: "I confirm the data is gone" }));
    await dialog.findByText(/counted 6 rows in 2 tables/);
    // now it asks for a reason and for the organisation's name
    const confirm = dialog.getByRole("button", { name: "Confirm anyway" });
    expect(confirm).toHaveProperty("disabled", true);
    fireEvent.change(dialog.getByLabelText(/Type demo to confirm/), { target: { value: "demo" } });
    fireEvent.click(confirm);
    await dialog.findByText(/at least 10 characters/);
    fireEvent.change(dialog.getByLabelText(/Why confirm while rows are counted/), { target: { value: "the app was shut down and its database restored empty" } });
    fireEvent.click(dialog.getByRole("button", { name: "Confirm anyway" }));
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies[1]).toEqual({ override_hold: true, reason: "the app was shut down and its database restored empty" });
    await waitFor(() => expect(screen.queryByRole("heading", { name: /Confirm that AgentCanvas/ })).toBeNull());
  });

  it("says why the word given on purpose was refused, and no longer when it is asked again", async () => {
    renderPortal("/operator/deletions", routes({
      "GET /v1/tenants/t9/bindings": { body: { items: [held()] } },
      "POST /admin/v1/tenants/t9/apps/agentcanvas/bindings/main:data-deleted": (body) =>
        body ? problem(403, "forbidden", "sign in again with your second factor") : problem(409, "data-held", "the deletion is held: 6 rows"),
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Confirm data is gone" }));
    const dialog = within(screen.getByRole("heading", { name: /Confirm that AgentCanvas/ }).closest("dialog")!);
    fireEvent.click(dialog.getByRole("button", { name: "I confirm the data is gone" }));
    await dialog.findByText(/6 rows/);
    expect(dialog.queryByRole("alert")).toBeNull(); // the description says it
    fireEvent.change(dialog.getByLabelText(/Type demo to confirm/), { target: { value: "demo" } });
    fireEvent.change(dialog.getByLabelText(/Why confirm/), { target: { value: "the database was dropped" } });
    fireEvent.click(dialog.getByRole("button", { name: "Confirm anyway" }));
    expect((await dialog.findByRole("alert")).textContent).toContain("second factor");
    fireEvent.click(dialog.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm data is gone" }));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("says that Matura is counting when it had no recent count", async () => {
    renderPortal("/operator/deletions", routes({
      "POST /admin/v1/tenants/t9/apps/agentcanvas/bindings/main:data-deleted": { status: 202, body: { run: { id: "r9", kind: "check" }, binding: binding("main"), detail: "Matura is counting" } },
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Confirm data is gone" }));
    fireEvent.click(within(screen.getByRole("heading", { name: /Confirm that AgentCanvas/ }).closest("dialog")!).getByRole("button", { name: "I confirm the data is gone" }));
    await screen.findByText(/ask again in a minute/);
  });
});

describe("an organisation's apps", () => {
  it("say what a binding waits for, and who must act", async () => {
    renderPortal("/t/t1/apps", {
      ...signedIn("owner"),
      "GET /v1/apps": apps,
      "GET /v1/tenants/t1/apps": { body: { items: [{ app: "agentcanvas", status: "enabled", placement: { mode: "shared", manager: "app", state: "requested" } }] } },
      "GET /v1/tenants/t1/grants": { body: { items: [] } },
      "GET /v1/tenants/t1/members": { body: { items: [] } },
      "GET /v1/tenants/t1/workspaces": { body: { items: [] } },
      "GET /v1/tenants/t1/bindings": { body: { items: [binding("main", { tenant_id: "t1", state: "requested", waiting: "the app has not registered its storage and confirmed it is ready (PUT, then POST :ready, on the app's bindings API)" })] } },
    });
    const services = within(await screen.findByRole("region", { name: "Services of AgentCanvas" }));
    expect(services.getByText(/Waiting for the app: the app has not registered its storage/)).toBeTruthy();
  });
});
