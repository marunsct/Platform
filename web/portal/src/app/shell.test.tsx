// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The shell: the grouped rail, the top bar, titles, the command palette, shortcuts, the skip link and the phone menu.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { renderPortal, signedIn, type Routes } from "../test/harness";
import { setSingleKeys } from "./shortcuts";

const routes = (role: "owner" | "member" = "owner"): Routes => ({
  ...signedIn(role),
  "GET /v1/tenants/t1/members": { body: { items: [{ tenant_id: "t1", user_id: "u2", email: "bo@acme.test", display_name: "Bo Berg", tenant_role: "member", status: "active", source: "invitation", joined_at: "2026-01-01T00:00:00Z" }] } },
  "GET /v1/tenants/t1/grants": { body: { items: [] } },
  "GET /v1/tenants/t1/workspaces": { body: { items: [] } },
  "GET /v1/tenants/t1/apps": { body: { items: [] } },
  "GET /v1/tenants/t1/invitations": { body: { items: [] } },
  "GET /v1/tenants/t1/support-access": { body: { items: [] } },
  "GET /v1/tenants/t1/signup-links": { body: { items: [] } },
  "GET /v1/tenants/t1/launcher": { body: { items: [] } },
});

const main = () => screen.getByRole("navigation", { name: "Main" });
const press = (key: string, more: object = {}) => fireEvent.keyDown(document.activeElement ?? document.body, { key, ...more });
const heading = (name: string) => screen.findByRole("heading", { level: 1, name });

beforeEach(() => {
  localStorage.clear();
  setSingleKeys(true);
});

describe("the rail and the top bar", () => {
  it("groups the pages, keeps one My account link, and names the place in breadcrumbs and in the tab", async () => {
    renderPortal("/t/t1/members", routes());
    await heading("Members");
    expect(within(main()).getAllByRole("link").map((a) => a.textContent)).toEqual([
      "Overview", "Members", "Invitations", "App access", "Roles", "Role collections", "Workspaces", "Agents", "Single sign-on", "Directory sync", "Audit log", "Settings", "My account",
    ]);
    for (const group of ["People", "Access", "Security"]) expect(within(main()).getByText(group)).toBeTruthy();
    const crumbs = screen.getByRole("navigation", { name: "Breadcrumb" });
    expect(within(crumbs).getByRole("link", { name: "Acme" }).getAttribute("href")).toBe("/portal/t/t1");
    expect(within(crumbs).getByText("Members").getAttribute("aria-current")).toBe("page");
    expect(document.title).toBe("Members · Acme · Matura");
  });

  it("leaves the organisation out of the title of a page of the person's own", async () => {
    renderPortal("/account", routes());
    await heading("My account");
    expect(document.title).toBe("My account · Matura");
  });

  it("says Installation in the operator area, on the rail and in the title", async () => {
    const { container } = renderPortal("/operator/plans", { ...signedIn(null, true), "GET /admin/v1/plans": { body: { items: [] } } });
    await heading("Plans");
    expect(screen.getByText("Installation: operator pages, across every organisation")).toBeTruthy();
    expect(container.querySelector("[data-rail]")!.className).toContain("rail-installation");
    expect(document.title).toBe("Plans · Installation · Matura");
    expect(screen.queryByRole("button", { name: "Apps" })).toBeNull();
  });

  it("starts with a link that moves the focus to the page", async () => {
    const { container } = renderPortal("/t/t1/members", routes());
    await heading("Members");
    const skip = screen.getByRole("link", { name: "Skip to content" });
    expect(container.querySelector("a, button")).toBe(skip);
    fireEvent.click(skip);
    expect(document.activeElement).toBe(screen.getByRole("main"));
  });

  it("folds the rail, keeps the links' names and remembers it", async () => {
    renderPortal("/t/t1/members", routes());
    await heading("Members");
    fireEvent.click(screen.getByRole("button", { name: "Collapse sidebar" }));
    expect(localStorage.getItem("matura.portal.rail")).toBe("collapsed");
    expect(within(main()).getByRole("link", { name: "Members" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Expand sidebar" })).toBeTruthy();
  });

  it("opens the navigation in a dialog and closes it when a page is chosen", async () => {
    renderPortal("/t/t1/members", routes());
    await heading("Members");
    fireEvent.click(screen.getByRole("button", { name: "Open menu" }));
    const menu = await screen.findByRole("dialog", { name: "Menu" });
    fireEvent.click(await within(menu).findByRole("link", { name: "Workspaces" }));
    await heading("Workspaces");
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Menu" })).toBeNull());
  });
});

describe("the command palette and the shortcuts", () => {
  it("opens with Ctrl K, finds a member by name and goes to a page", async () => {
    const { router } = renderPortal("/t/t1", routes());
    await heading("Acme");
    press("k", { ctrlKey: true });
    const palette = await screen.findByRole("dialog", { name: "Search" });
    const box = await within(palette).findByRole("combobox");
    expect(within(palette).getByRole("option", { name: "Invite people" })).toBeTruthy();
    fireEvent.change(box, { target: { value: "bo berg" } });
    expect(await within(palette).findByRole("option", { name: "Bo Berg" })).toBeTruthy();
    fireEvent.change(box, { target: { value: "directory" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(router.state.location.pathname).toBe("/t/t1/scim"));
  });

  it("goes to a page with g and a letter, unless typing or turned off", async () => {
    const { router } = renderPortal("/t/t1/members", routes());
    await heading("Members");
    const search = await screen.findByRole("textbox", { name: "Search members" });
    search.focus();
    press("g");
    press("w");
    press("/");
    expect(router.state.location.pathname).toBe("/t/t1/members");
    expect(screen.queryByRole("dialog", { name: "Search" })).toBeNull();
    search.blur();
    act(() => setSingleKeys(false));
    press("g");
    press("w");
    expect(router.state.location.pathname).toBe("/t/t1/members");
    act(() => setSingleKeys(true));
    press("g");
    press("w");
    await heading("Workspaces");
  });

  it("offers a member no page they may not open", async () => {
    const { router } = renderPortal("/t/t1/members", routes("member"));
    await heading("Members");
    press("g");
    press("i");
    press("g");
    press("s");
    expect(router.state.location.pathname).toBe("/t/t1/members");
    press("?");
    expect(await screen.findByRole("dialog", { name: "Keyboard shortcuts" })).toBeTruthy();
  });
});

describe("switching organisation", () => {
  const second = (role: string): Routes => {
    const base = routes();
    const acme = (base["GET /v1/me/tenants"] as { body: { items: object[] } }).body.items[0]!;
    return { ...base, "GET /v1/me/tenants": { body: { items: [acme, { ...acme, id: "t2", slug: "beta", name: "Beta", tenant_role: role }] } } };
  };
  const cases = [
    ["a collection's page to the list of collections", "/t/t1/collections/c1", "owner", "/t/t2/collections"],
    ["an admin page to the Overview where one is a member", "/t/t1/scim", "member", "/t/t2"],
    ["any other page to the same page", "/t/t1/members", "member", "/t/t2/members"],
  ] as const;

  it.each(cases)("leads from %s", async (_, from, role, to) => {
    const { router } = renderPortal(from, second(role));
    fireEvent.click(await screen.findByRole("button", { name: /Acme/ }));
    fireEvent.click(await screen.findByRole("option", { name: /Beta/ }));
    await waitFor(() => expect(router.state.location.pathname.replace(/\/$/, "")).toBe(to));
  });

  it.each(cases)("in the palette leads from %s", async (_, from, role, to) => {
    const { router } = renderPortal(from, second(role));
    await screen.findByRole("button", { name: /Acme/ });
    press("k", { ctrlKey: true });
    fireEvent.click(await screen.findByRole("option", { name: "Beta" }));
    await waitFor(() => expect(router.state.location.pathname.replace(/\/$/, "")).toBe(to));
  });
});
