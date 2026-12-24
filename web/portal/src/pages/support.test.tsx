// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Support access, the organisation's side: the Settings page and the banner while a request waits.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderPortal, signedIn, type Role, type Routes } from "../test/harness";

const tenant = { id: "t1", slug: "acme", name: "Acme", kind: "company", status: "active", plan: null, data_mode_default: "shared", support_access: "approval", version: 4, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" };

const request = (state: string) => ({
  id: "s1", tenant_id: "t1", operator_id: "o1", operator_email: "op@host.test", reason: "ticket 7", duration_minutes: 90, state, auto_approved: false,
  requested_at: new Date().toISOString(), decided_by: state === "pending" ? null : "u1", expires_at: state === "active" ? new Date(Date.now() + 3_600_000).toISOString() : null,
  ended_by: state === "revoked" ? "u1" : null, last_used_at: null, uses: 0,
});

function routes(role: Role, state: { now: string }): Routes {
  const answer = (to: string) => () => {
    state.now = to;
    return { body: request(to) };
  };
  return {
    ...signedIn(role),
    "GET /v1/me/tenants": { body: { items: [{ ...tenant, tenant_role: role }] } },
    "GET /v1/tenants/t1": { body: tenant },
    "GET /v1/tenants/t1/members": { body: { items: [{ tenant_id: "t1", user_id: "u1", tenant_role: role, status: "active", email: "ann@acme.test" }] } },
    "GET /v1/tenants/t1/support-access": () => ({ body: { items: [request(state.now)] } }),
    "GET /v1/tenants/t1/entitlements": { body: { tenant_id: "t1", plan: null, limits: {}, overrides: {}, usage: { members: 1, workspaces: 1, agents: 0, apps: [], meters: [] } } },
    "POST /v1/tenants/t1/support-access/s1:approve": answer("active"),
    "POST /v1/tenants/t1/support-access/s1:deny": answer("denied"),
    "POST /v1/tenants/t1/support-access/s1:revoke": answer("revoked"),
  };
}

describe("a pending support access request", () => {
  it("is on every page for an owner, who approves it and later revokes it", async () => {
    const state = { now: "pending" };
    const { calls } = renderPortal("/t/t1/members", routes("owner", state));
    const banner = await screen.findByRole("region", { name: "Support access request" });
    expect(banner.textContent).toContain("op@host.test");
    expect(banner.textContent).toContain("1 hour 30 minutes");
    expect(banner.textContent).toContain("ticket 7");
    fireEvent.click(within(banner).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(screen.queryByRole("region", { name: "Support access request" })).toBeNull());
    expect(calls).toContain("POST /v1/tenants/t1/support-access/s1:approve");

    fireEvent.click(screen.getByRole("link", { name: "Settings" }));
    const row = await screen.findByRole("row", { name: /op@host.test/ });
    await waitFor(() => expect(row.textContent).toContain("approved by ann@acme.test"));
    fireEvent.click(within(row).getByRole("button", { name: "Revoke" }));
    await screen.findByText("revoked");
    expect(calls).toContain("POST /v1/tenants/t1/support-access/s1:revoke");
  });

  it("can be denied", async () => {
    const state = { now: "pending" };
    const { calls } = renderPortal("/t/t1/settings", routes("owner", state));
    const row = await screen.findByRole("row", { name: /op@host.test/ });
    fireEvent.click(within(row).getByRole("button", { name: "Deny" }));
    await screen.findByText("denied");
    expect(calls).toContain("POST /v1/tenants/t1/support-access/s1:deny");
  });

  it("is shown to an admin without buttons, and so is the list", async () => {
    renderPortal("/t/t1/settings", routes("admin", { now: "pending" }));
    await screen.findByRole("region", { name: "Support access request" });
    await screen.findByRole("row", { name: /op@host.test/ });
    // the rest of Settings has the security policy, which admins change
    const section = screen.getByRole("region", { name: "Support access" });
    expect(within(section).queryAllByRole("button")).toEqual([]);
    expect(within(section).queryByRole("combobox")).toBeNull();
    expect(within(screen.getByRole("region", { name: "Support access request" })).queryAllByRole("button")).toEqual([]);
    screen.getByText("With an owner's approval");
  });

  it("is not looked for by a member, who has no Settings page", async () => {
    const { calls } = renderPortal("/t/t1/settings", routes("member", { now: "pending" }));
    await screen.findByText("You need admin access");
    expect(screen.queryByRole("link", { name: "Settings" })).toBeNull();
    expect(calls.some((c) => c.includes("support-access"))).toBe(false);
  });
});

describe("the support access setting", () => {
  it("is changed by an owner with Save, against the version they saw", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/settings", {
      ...routes("owner", { now: "ended" }),
      "PATCH /v1/tenants/t1": (body) => {
        sent.push(body);
        return { body: { ...tenant, support_access: "off", version: 5 } };
      },
    });
    const group = await screen.findByRole("group", { name: "Who may open this organisation" });
    const save = screen.getByRole("button", { name: "Save support access" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    // an arrow key moves the choice, as a click does; it saves nothing
    fireEvent.click(within(group).getByRole("radio", { name: "Without approval" }));
    fireEvent.click(within(group).getByRole("radio", { name: "Off" }));
    expect(sent).toEqual([]);
    fireEvent.click(save);
    await screen.findByText("Support access setting saved");
    expect(sent).toEqual([{ support_access: "off" }]);
    expect((within(group).getByRole("radio", { name: "Off" }) as HTMLInputElement).checked).toBe(true);
  });

  it("asks for the person who answered, not for every member", async () => {
    const { calls } = renderPortal("/t/t1/settings", routes("owner", { now: "denied" }));
    const row = await screen.findByRole("row", { name: /op@host.test/ });
    await waitFor(() => expect(row.textContent).toContain("denied by ann@acme.test"));
    expect(calls.filter((c) => c.includes("/members"))).toEqual(["GET /v1/tenants/t1/members?user_id=u1&limit=100"]);
  });
});
