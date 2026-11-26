// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderPortal, signedIn, type Routes } from "../test/harness";

const stats: Routes = {
  "GET /admin/v1/stats": {
    body: { tenants: { total: 3, active: 2, suspended: 1 }, users: { total: 12, active: 12 }, apps: { total: 1, items: [{ app: "notes", status: "active", tenants: 2 }] } },
  },
};

describe("the operator area", () => {
  it("shows an operator the installation's counts", async () => {
    renderPortal("/operator", { ...signedIn(null, true), ...stats });
    await screen.findByRole("heading", { level: 1, name: "Dashboard" });
    const orgs = await screen.findByRole("region", { name: "Tenants" });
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
    expect(screen.queryByRole("menuitem", { name: "Installation" })).toBeNull();
  });

  it("is first in an operator's switcher, which lists their own organisations only", async () => {
    const { calls } = renderPortal("/account", { ...signedIn("owner", true), ...stats });
    fireEvent.click(await screen.findByRole("button", { name: /Acme/ }));
    const items = within(screen.getByRole("menu")).getAllByRole("menuitem");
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

    const box = screen.getByLabelText("Search tenants");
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
