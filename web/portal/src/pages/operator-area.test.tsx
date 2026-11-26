// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen, within } from "@testing-library/react";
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
