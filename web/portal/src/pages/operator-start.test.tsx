// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The operator area of a fresh installation: what to do first, and how it goes away once done.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderPortal, signedIn, type Routes } from "../test/harness";

const routes = (tenants: number, apps: number): Routes => ({
  ...signedIn(null, true),
  "GET /admin/v1/stats": {
    body: { tenants: { total: tenants, ...(tenants ? { active: tenants } : {}) }, users: { total: 1, active: 1 }, apps: { total: apps, items: apps ? [{ app: "notes", status: "active", tenants: 0 }] : [] } },
  },
  "GET /admin/v1/tenants": { body: { items: [] } },
  "GET /admin/v1/plans": { body: { items: [] } },
  "GET /v1/apps": { body: { items: [] } },
});
const start = () => screen.findByRole("region", { name: "Getting started" });

describe("a fresh installation", () => {
  it("offers the first steps on the dashboard, none done", async () => {
    renderPortal("/operator", routes(0, 0));
    const steps = within(await start()).getAllByRole("listitem");
    expect(steps.map((s) => s.textContent)).toEqual(["To do: Register your first app", "To do: Create an organisation"].map((t) => expect.stringContaining(t)));
    fireEvent.click(within(steps[0]!).getByRole("button", { name: "Register your first app" }));
    expect(await screen.findByRole("dialog", { name: /Register/ })).toBeTruthy();
  });

  it("opens the new organisation's form from the list", async () => {
    renderPortal("/operator", routes(0, 0));
    fireEvent.click(within(await start()).getByRole("button", { name: "Create an organisation" }));
    expect(await screen.findByRole("dialog", { name: "New organisation" })).toBeTruthy();
  });

  it("offers it in the empty count too", async () => {
    renderPortal("/operator", routes(0, 1));
    fireEvent.click(within(await screen.findByRole("region", { name: "Organisations" })).getByRole("button", { name: "Create an organisation" }));
    expect(await screen.findByRole("dialog", { name: "New organisation" })).toBeTruthy();
  });

  it("ticks off what is done", async () => {
    renderPortal("/operator", routes(0, 1));
    const [app, organisation] = within(await start()).getAllByRole("listitem");
    expect(app!.textContent).toContain("Done: Register your first app");
    expect(within(app!).queryByRole("button")).toBeNull();
    expect(within(organisation!).getByRole("button", { name: "Create an organisation" })).toBeTruthy();
  });

  it("shows no list once both exist", async () => {
    renderPortal("/operator", routes(1, 1));
    await screen.findByRole("region", { name: "Apps" });
    expect(screen.queryByRole("region", { name: "Getting started" })).toBeNull();
  });

  it.each([
    ["the dashboard's apps", "/operator", "No apps registered", "Register your first app", /Register/],
    ["the apps", "/operator/apps", "No apps registered", "Register your first app", /Register/],
    ["the organisations", "/operator/tenants", "No organisations yet", "Create an organisation", "New organisation"],
  ])("%s, empty, offer what to do", async (_, path, title, action, dialog) => {
    renderPortal(path, routes(1, 0));
    const box = (await screen.findByText(title)).parentElement!;
    fireEvent.click(within(box).getByRole("button", { name: action }));
    expect(await screen.findByRole("dialog", { name: dialog })).toBeTruthy();
  });

  it("offers nothing to create where a search found nothing", async () => {
    renderPortal("/operator/tenants?q=zz", routes(1, 0));
    await screen.findByText("No organisation matches");
    await waitFor(() => expect(screen.queryByRole("button", { name: "Create an organisation" })).toBeNull());
  });
});
