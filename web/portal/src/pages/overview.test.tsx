// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The organisation's home below its apps, and the choices of appearance on My account.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { invitationsRoute, membersRoute, problem, renderPortal, signedIn, type Role, type Routes } from "../test/harness";

const none = { body: { items: [] } };
const soon = new Date(Date.now() + 86_400_000).toISOString();
const routes = (role: Role, over: Routes = {}): Routes => ({
  ...signedIn(role),
  ...Object.fromEntries(["members", "apps", "workspaces", "invitations", "support-access", "launcher", "domains", "audit/sinks"].map((p) => [`GET /v1/tenants/t1/${p}`, none])),
  "GET /v1/tenants/t1/members": membersRoute([]),
  "GET /v1/tenants/t1/invitations": invitationsRoute([]),
  "GET /v1/tenants/t1/entitlements": { body: { tenant_id: "t1", plan: null, limits: {}, overrides: null, usage: { members: 1, workspaces: 0, agents: 0, apps: [], meters: [] } } },
  "GET /v1/tenants/t1/audit": none,
  ...over,
});

beforeEach(() => localStorage.clear());

describe("an organisation's home", () => {
  it("shows its name before its record has been read, and lets nobody rename it until then", async () => {
    renderPortal("/t/t1", routes("owner", { "GET /v1/tenants/t1": () => ({ status: 200, raw: new ReadableStream() }) }));
    await screen.findByRole("heading", { level: 1, name: "Acme" });
    expect((screen.getByRole("button", { name: "Rename" }) as HTMLButtonElement).disabled).toBe(true);
    expect(document.title).toBe("Overview · Acme · Matura");
  });

  it("keeps what was typed when the new name is refused, and says why in the dialog", async () => {
    renderPortal("/t/t1", routes("owner", { "PATCH /v1/tenants/t1": problem(412, "version-mismatch", "someone changed it meanwhile") }));
    await waitFor(() => expect((screen.getByRole("button", { name: "Rename" }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: "Rename" }));
    const d = await screen.findByRole("dialog", { name: "Rename organisation" });
    fireEvent.change(within(d).getByLabelText("Name"), { target: { value: "Acme Two" } });
    fireEvent.click(within(d).getByRole("button", { name: "Save" }));
    expect((await within(d).findByRole("alert")).closest("[aria-live]")).toBeNull(); // the dialog's own words
    expect((within(d).getByLabelText("Name") as HTMLInputElement).value).toBe("Acme Two");
  });

  it("shows a member the number of people, without the list", async () => {
    const { calls } = renderPortal("/t/t1", routes("member", { "GET /v1/tenants/t1/members": membersRoute(Array.from({ length: 2500 }, (_, i) => ({ user_id: `p${i}`, status: "active" }))) }));
    await screen.findByRole("link", { name: /^Members 2500$/ });
    expect(calls.filter((c) => c.includes("/members"))).toEqual(["GET /v1/tenants/t1/members?limit=1&count=true"]);
  });

  it("lists what needs attention, each linked to where it is dealt with", async () => {
    const { calls } = renderPortal(
      "/t/t1",
      routes("owner", {
        "GET /v1/tenants/t1/invitations": invitationsRoute([{ id: "i1", state: "pending", expires_at: soon }]),
        "GET /v1/tenants/t1/audit/sinks": { body: { items: [{ id: "s1", status: "failing" }] } },
        "GET /v1/tenants/t1/domains": { body: { items: [{ domain: "acme.test", verified: false }] } },
        "GET /v1/tenants/t1/entitlements": { body: { tenant_id: "t1", plan: { id: "p", name: "Team" }, limits: { max_members: 1 }, overrides: null, usage: { members: 1, workspaces: 0, agents: 0, apps: [], meters: [] } } },
      }),
    );
    const list = await screen.findByRole("region", { name: "Needs attention" });
    const href = async (name: string) => (await within(list).findByRole("link", { name })).getAttribute("href");
    expect(await href("1 invitation expires within two days")).toBe("/portal/t/t1/invitations");
    expect(await href("Members: at the limit (1 of 1)")).toBe("/portal/t/t1/settings");
    expect(await href("An audit streaming destination is failing")).toBe("/portal/t/t1/audit?view=destinations");
    expect(await href("Domain acme.test is waiting for verification")).toBe("/portal/t/t1/sso");
    expect(calls.filter((c) => c.endsWith("/sso"))).toEqual([]); // no verified domain: not asked
    expect(await screen.findByText("Plan: Team")).toBeTruthy();
    expect(screen.getByText("No events yet.")).toBeTruthy();
  });

  it("says single sign-on is connected but not required from the domains' answer, without asking for the connection", async () => {
    const domains = (sso_only: boolean) => ({ body: { items: [{ domain: "acme.test", verified: true }], sso: { connected: true, sso_only } } });
    const { calls } = renderPortal("/t/t1", routes("admin", { "GET /v1/tenants/t1/domains": domains(false) }));
    const list = await screen.findByRole("region", { name: "Needs attention" });
    expect((await within(list).findByRole("link", { name: "Single sign-on is connected but not required" })).getAttribute("href")).toBe("/portal/t/t1/sso");
    expect(calls.filter((c) => c.endsWith("/sso"))).toEqual([]); // …/sso answers 404 while nothing is connected
  });

  it("leaves out what cannot be read, and all of it when nothing needs attention", async () => {
    renderPortal("/t/t1", routes("admin", { "GET /v1/tenants/t1/audit": problem(500, "internal", "broken") }));
    await screen.findByRole("region", { name: "Plan and usage" });
    await waitFor(() => expect(screen.queryByRole("region", { name: "Recent activity" })).toBeNull());
    expect(screen.queryByRole("region", { name: "Needs attention" })).toBeNull();
  });

  it("tells the latest events in sentences", async () => {
    const page = { items: [{ id: 1, time: "2026-12-01T10:00:00Z", action: "tenant_app.enabled", actor: { kind: "user", id: "u1" }, target: "tenants/t1/apps/notes", data: { app: "notes" } }], names: { users: { u1: "Ana Ito" }, apps: { notes: "Notes" } } };
    const { calls } = renderPortal("/t/t1", routes("owner", { "GET /v1/tenants/t1/audit": { body: page } }));
    const recent = await screen.findByRole("region", { name: "Recent activity" });
    expect(await within(recent).findByText("Ana Ito enabled Notes.")).toBeTruthy();
    expect(within(recent).queryByText(/tenant_app/)).toBeNull();
    expect(calls).toContain("GET /v1/tenants/t1/audit?limit=5&include=names");
  });

  it("asks nothing of the admin pages for a member", async () => {
    const { calls } = renderPortal("/t/t1", routes("member"));
    await screen.findByText("No apps yet");
    expect(calls.filter((c) => /\/(invitations|workspaces|audit|entitlements|domains|support-access)/.test(c))).toEqual([]);
    expect(screen.queryByText("Pending invitations")).toBeNull();
  });
});

describe("appearance on My account", () => {
  it("keeps the theme, the shortcuts and the sidebar in the browser", async () => {
    renderPortal("/account", signedIn("owner"));
    fireEvent.click(await screen.findByRole("radio", { name: "Dark" }));
    expect(localStorage.getItem("matura.portal.theme")).toBe("dark");
    fireEvent.click(screen.getByRole("switch", { name: "Single-key shortcuts" }));
    expect(localStorage.getItem("matura.portal.shortcuts")).toBe("off");
    fireEvent.click(screen.getByRole("switch", { name: "Collapsed sidebar" }));
    expect(localStorage.getItem("matura.portal.rail")).toBe("collapsed");
    expect(screen.getByRole("button", { name: "Expand sidebar" })).toBeTruthy(); // the rail follows
    fireEvent.click(screen.getByRole("switch", { name: "Single-key shortcuts" }));
    fireEvent.click(screen.getByRole("radio", { name: "System" }));
  });
});
