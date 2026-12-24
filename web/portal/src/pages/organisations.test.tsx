// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Choosing an organisation in the portal (technical specification §5.3).
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { renderPortal, signedIn, type Routes } from "../test/harness";

const org = (id: string, slug: string, over: Record<string, unknown> = {}) => ({
  id, slug, name: slug[0]!.toUpperCase() + slug.slice(1), kind: "company", status: "active", plan: null, data_mode_default: "shared",
  version: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z", tenant_role: "owner", ...over,
});

function mine(list: ReturnType<typeof org>[], operator = false): Routes {
  const routes: Routes = { ...signedIn(null, operator), "GET /v1/me/tenants": { body: { items: list } } };
  for (const t of list) {
    routes[`GET /v1/tenants/${t.id}`] = { body: t };
    routes[`GET /v1/tenants/${t.id}/members`] = { body: { items: [] } };
  }
  return routes;
}

const session = (sid: string) => ({ identity: () => ({ sub: "u1", sid, email: "ann@acme.test" }) });
const two = [org("t1", "acme"), org("t2", "globex", { last_used: true })];
const heading = (name: string) => screen.findByRole("heading", { level: 1, name });
const links = () => within(screen.getByRole("list", { name: "Organisations" })).getAllByRole("link");

beforeEach(() => localStorage.clear());

describe("landing on the portal", () => {
  it("shows several organisations once per sign-in session, then opens the one used last", async () => {
    renderPortal("/", mine(two), session("s1"));
    await heading("Organisations");
    expect(links().map((l) => l.getAttribute("href"))).toEqual(["/portal/t/t1", "/portal/t/t2"]);
    expect(links()[1]!.textContent).toContain("Last used"); // the server's, this browser remembering none
    expect(document.activeElement).toBe(links()[1]);
    cleanup();
    renderPortal("/", mine(two), session("s1")); // a reload
    await heading("Globex");
    cleanup();
    renderPortal("/", mine(two), session("s2")); // a new sign-in
    await heading("Organisations");
  });

  it("prefers the organisation remembered in the browser to the server's", async () => {
    localStorage.setItem("matura.portal.tenant", "t1");
    localStorage.setItem("matura.portal.session", "s1");
    renderPortal("/", mine(two), session("s1"));
    await heading("Acme");
  });

  it("opens the only organisation without asking", async () => {
    renderPortal("/", mine([org("t1", "acme")]), session("s1"));
    await heading("Acme");
  });

  it("never lands in a suspended organisation or one pending deletion", async () => {
    localStorage.setItem("matura.portal.tenant", "t1");
    localStorage.setItem("matura.portal.session", "s1");
    const list = [org("t1", "acme", { status: "suspended", last_used: true }), org("t2", "globex", { status: "pending_deletion" }), org("t3", "initech")];
    renderPortal("/", mine(list), session("s1"));
    await heading("Initech");
    cleanup();
    localStorage.clear();
    renderPortal("/", mine([org("t1", "acme", { status: "suspended" })]), session("s1"));
    await heading("Organisations");
    expect(links()[0]!.textContent).toContain("suspended");
  });

  it("takes an operator without an organisation to the installation", async () => {
    renderPortal("/", mine([], true), session("s1"));
    await heading("Dashboard");
  });

  it("lists the installation first for an operator", async () => {
    renderPortal("/", mine(two, true), session("s1"));
    await heading("Organisations");
    expect(links()[0]!.textContent).toContain("Installation");
  });
});

describe("the organisations page", () => {
  it("has a search above seven organisations, saying how many match", async () => {
    const list = Array.from({ length: 8 }, (_, i) => org(`t${i}`, `company-${i}`));
    renderPortal("/organisations", mine(list), session("s1"));
    const box = await screen.findByRole("searchbox", { name: "Search organisations" });
    fireEvent.change(box, { target: { value: "COMPANY-5" } });
    expect(links()).toHaveLength(1);
    expect(screen.getByRole("status").textContent).toBe("Organisations shown: 1");
    fireEvent.change(box, { target: { value: "nowhere" } });
    expect(screen.getByRole("status").textContent).toBe("No organisation matches your search.");
  });

  it("has none with seven or fewer", async () => {
    renderPortal("/organisations", mine(two), session("s1"));
    await heading("Organisations");
    await screen.findByRole("list", { name: "Organisations" });
    expect(screen.queryByRole("searchbox")).toBeNull();
  });
});

describe("links into an organisation", () => {
  it("accepts the address name and replaces it with the id", async () => {
    const { calls } = renderPortal("/t/globex/members", mine(two), session("s1"));
    await heading("Members");
    await waitFor(() => expect(calls).toContain("GET /v1/tenants/t2/members?limit=50&count=true"));
    expect(calls.filter((c) => c.includes("/v1/tenants/globex"))).toEqual([]);
    expect(screen.getByRole("link", { name: "Members" }).getAttribute("href")).toBe("/portal/t/t2/members");
    expect(localStorage.getItem("matura.portal.session")).toBe("s1"); // not asked after a deep link
  });

  it("says who is signed in when the organisation is not theirs", async () => {
    const signOut = { ...session("s1"), signOut: () => localStorage.setItem("signed-out", "yes") };
    const { calls } = renderPortal("/t/t9/members", mine(two), signOut);
    await screen.findByText("Not a member of this organisation");
    screen.getByText("You are signed in as ann@acme.test and are not a member of this organisation.");
    expect(calls.filter((c) => c.includes("/v1/tenants/t9"))).toEqual([]);
    expect(screen.queryByRole("link", { name: "Members" })).toBeNull();
    expect(localStorage.getItem("matura.portal.tenant")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Sign in as someone else" }));
    expect(localStorage.getItem("signed-out")).toBe("yes");
    fireEvent.click(screen.getByRole("link", { name: "Choose an organisation" }));
    await heading("Organisations");
  });
});

describe("the switcher", () => {
  const many = [
    ...Array.from({ length: 30 }, (_, i) => org(`t${i}`, `company-${String(i).padStart(2, "0")}`)),
    org("ts", "stopped", { status: "suspended" }),
  ];
  const open = async (name: RegExp) => {
    fireEvent.click(await screen.findByRole("button", { name }));
    return within(screen.getByRole("dialog", { name: "Switch organisation" }));
  };
  const key = (el: Element, k: string) => fireEvent.keyDown(el, { key: k });

  it("filters as one types and switches on Enter, keeping the page", async () => {
    renderPortal("/t/t0/members", mine(many), session("s1"));
    const popup = await open(/Company-00/);
    const box = popup.getByRole("combobox", { name: "Search organisations" });
    expect(document.activeElement).toBe(box);
    const active = () => document.getElementById(box.getAttribute("aria-activedescendant")!)!.textContent;
    expect(active()).toContain("Company-00");
    key(box, "ArrowDown");
    expect(active()).toContain("Company-01");
    key(box, "End");
    expect(active()).toContain("Stopped");
    expect(active()).toContain("suspended");
    key(box, "ArrowDown"); // round to the top
    expect(active()).toContain("Company-00");
    key(box, "ArrowUp");
    key(box, "Home");
    expect(active()).toContain("Company-00");
    fireEvent.change(box, { target: { value: "nowhere" } });
    expect(popup.getByRole("status").textContent).toBe("No organisation matches your search.");
    expect(box.getAttribute("aria-activedescendant")).toBeNull();
    key(box, "Enter"); // nothing to choose
    fireEvent.change(box, { target: { value: "company-17" } });
    expect(popup.getAllByRole("option")).toHaveLength(1);
    key(box, "Enter");
    expect(screen.queryByRole("dialog", { name: "Switch organisation" })).toBeNull();
    await screen.findByRole("button", { name: /Company-17/ });
    await waitFor(() => expect(screen.getByRole("link", { name: "Members" }).getAttribute("aria-current")).toBe("page"));
    expect(screen.getByRole("link", { name: "Members" }).getAttribute("href")).toBe("/portal/t/t17/members");
    expect(localStorage.getItem("matura.portal.tenant")).toBe("t17");
  });

  it("works from the keyboard without a search, closes on Escape and leads to all organisations", async () => {
    renderPortal("/t/t1/members", mine(two), session("s1"));
    let popup = await open(/Acme/);
    const list = popup.getByRole("listbox", { name: "Organisations" });
    expect(popup.queryByRole("combobox")).toBeNull();
    expect(document.activeElement).toBe(list);
    expect(popup.getByRole("option", { name: /Acme/ }).getAttribute("aria-current")).toBe("true");
    key(list, "Escape");
    expect(screen.queryByRole("dialog", { name: "Switch organisation" })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: /Acme/ }));
    popup = await open(/Acme/);
    key(popup.getByRole("listbox"), "ArrowDown");
    key(popup.getByRole("listbox"), "Enter");
    await screen.findByRole("button", { name: /Globex/ });
    popup = await open(/Globex/);
    fireEvent.click(popup.getByRole("link", { name: "All organisations" }));
    await heading("Organisations");
  });
});
