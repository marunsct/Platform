// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Settings: the plan and usage, deleting the organisation, and restoring it while that is pending.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderPortal, signedIn, type Role, type Routes } from "../test/harness";

const tenant = (over: Record<string, unknown> = {}) => ({ id: "t1", slug: "acme", name: "Acme", kind: "company", status: "active", plan: "team", data_mode_default: "shared", support_access: "approval", version: 4, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z", ...over });
const pending = { status: "pending_deletion", purge_after: "2027-03-15T12:00:00Z", version: 5 };

function routes(role: Role, state: { over: Record<string, unknown> }): Routes {
  const change = (to: Record<string, unknown>) => () => {
    state.over = to;
    return { body: tenant(to) };
  };
  return {
    ...signedIn(role),
    "GET /v1/me/tenants": () => ({ body: { items: [{ ...tenant(state.over), tenant_role: role }] } }),
    "GET /v1/tenants/t1": () => ({ body: tenant(state.over) }),
    "GET /v1/tenants/t1/entitlements": { body: { tenant_id: "t1", plan: { id: "team", name: "Team" }, limits: { max_members: 5 }, overrides: {}, usage: { members: 2, workspaces: 1, agents: 0, apps: [], meters: [] } } },
    "GET /v1/tenants/t1/support-access": { body: { items: [] } },
    "GET /v1/tenants/t1/members": { body: { items: [] } },
    "DELETE /v1/tenants/t1": change(pending),
    "POST /v1/tenants/t1:restore": change({ version: 6 }),
  };
}

describe("deleting an organisation", () => {
  it("shows the plan and usage, needs the name typed, shows the purge date and restores", async () => {
    const state = { over: {} };
    const { calls } = renderPortal("/t/t1/settings", routes("owner", state));
    const row = await screen.findByRole("row", { name: /^Members/ });
    expect(row.textContent).toContain("5");
    screen.getByText(/Plan: Team/);
    fireEvent.click(await screen.findByRole("button", { name: "Delete organisation" }));
    const confirm = screen.getByRole("button", { name: "Delete Acme" });
    fireEvent.change(screen.getByLabelText("Type the organisation's name to confirm"), { target: { value: "acme" } });
    expect(confirm).toHaveProperty("disabled", true);
    fireEvent.change(screen.getByLabelText("Type the organisation's name to confirm"), { target: { value: "Acme" } });
    fireEvent.click(confirm);
    await screen.findByText("Acme is pending deletion");
    // the toast says it first, then the page
    await waitFor(() => expect(screen.getByRole("main").textContent).toMatch(/Mar 15, 2027|15 Mar 2027/));
    expect(calls).toContain("DELETE /v1/tenants/t1");
    fireEvent.click(screen.getByRole("button", { name: "Restore organisation" }));
    await screen.findByRole("button", { name: "Delete organisation" });
    expect(calls).toContain("POST /v1/tenants/t1:restore");
  });

  it("shows a member the purge date, on any page, with nothing to press", async () => {
    const { calls } = renderPortal("/t/t1/members", routes("member", { over: pending }));
    await screen.findByText("Acme is pending deletion");
    const main = screen.getByRole("main");
    expect(main.textContent).toMatch(/2027/);
    expect(within(main).queryByRole("button")).toBeNull();
    expect(calls.some((c) => c.includes("/t1/members"))).toBe(false);
  });

  it("is not offered to an admin", async () => {
    renderPortal("/t/t1/settings", routes("admin", { over: {} }));
    await screen.findByRole("row", { name: /^Members/ });
    await waitFor(() => expect(screen.queryByRole("button", { name: "Delete organisation" })).toBeNull());
  });
});
