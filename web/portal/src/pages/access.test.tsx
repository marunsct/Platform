// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderPortal, signedIn } from "../test/harness";

const adminPages = [
  ["/t/t1/invitations", "see and send invitations"],
  ["/t/t1/agents", "manage agents"],
  ["/t/t1/sso", "manage single sign-on"],
  ["/t/t1/scim", "manage directory sync"],
  ["/t/t1/audit", "read the audit log"],
] as const;
const adminNav = ["Invitations", "Agents", "Single sign-on", "Directory sync", "Audit log"];

const nav = () => within(screen.getAllByRole("navigation", { name: "Main" })[0]!);

describe("admin pages", () => {
  it.each(adminPages)("%s tells a member they need admin access, without loading it", async (path, what) => {
    const { calls } = renderPortal(path, signedIn("member"));
    await screen.findByText("You need admin access");
    expect(screen.getByText(new RegExp(`can ${what}`))).toBeTruthy();
    expect(screen.queryByLabelText("Loading")).toBeNull();
    expect(screen.queryByRole("button", { name: /Add domain|New agent|New mapping|Invite people/ })).toBeNull();
    expect(calls.filter((c) => c.includes("/v1/tenants/t1/"))).toEqual([]);
  });

  it("are left out of a member's navigation", async () => {
    renderPortal("/t/t1/agents", signedIn("member"));
    await screen.findByText("You need admin access");
    expect(nav().getByRole("link", { name: "Members" })).toBeTruthy();
    for (const name of adminNav) expect(nav().queryByRole("link", { name })).toBeNull();
  });

  it("are in an admin's navigation, and open", async () => {
    renderPortal("/t/t1/sso", { ...signedIn("admin"), "GET /v1/tenants/t1/domains": { body: { items: [] } } });
    await screen.findByRole("button", { name: "Add domain" });
    await waitFor(() => expect(nav().getByRole("link", { name: "Audit log" })).toBeTruthy());
    for (const name of adminNav) expect(nav().getByRole("link", { name })).toBeTruthy();
    expect(screen.queryByText("You need admin access")).toBeNull();
  });
});

describe("an invitation to be an owner", () => {
  const invitation = (id: string, tenant_role: string) => ({ id, tenant_id: "t1", email: `${id}@acme.test`, tenant_role, app_roles: [], state: "pending", sent_count: 1, delivery: "link", deliver_to: null, expires_at: "2027-01-01T00:00:00Z", created_at: "2026-01-01T00:00:00Z" });
  const routes = { "GET /v1/tenants/t1/invitations": { body: { items: [invitation("olive", "owner"), invitation("mel", "member")] } } };

  it.each([
    ["admin", 1],
    ["owner", 2],
  ] as const)("can be resent and revoked: %s sees %i of each", async (role, n) => {
    renderPortal("/t/t1/invitations", { ...signedIn(role), ...routes });
    await screen.findByText("olive@acme.test");
    await waitFor(() => expect(screen.getAllByRole("button", { name: "Resend" })).toHaveLength(n));
    expect(screen.getAllByRole("button", { name: "Revoke" })).toHaveLength(n);
  });
});
