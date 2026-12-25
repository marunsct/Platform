// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The loaders ask for what the page asks for: after a link's intent, opening the page asks nothing more.
import { screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { invitationsRoute, membersRoute, renderPortal, signedIn, type Routes } from "../test/harness";

const none = { body: { items: [] } };
const tenantRoutes = (role: "owner" | "member"): Routes => ({
  ...signedIn(role),
  ...Object.fromEntries(
    ["members", "grants", "apps", "workspaces", "invitations", "support-access", "signup-links", "launcher", "bindings", "agents", "audit/sinks", "scim/tokens", "scim/group-mappings", "domains"].map(
      (p) => [`GET /v1/tenants/t1/${p}`, none],
    ),
  ),
  "GET /v1/tenants/t1/members": membersRoute([]),
  "GET /v1/tenants/t1/invitations": invitationsRoute([]),
  "GET /v1/tenants/t1/audit": none,
  "GET /v1/tenants/t1/entitlements": { body: { tenant_id: "t1", plan: null, limits: {}, overrides: null, usage: { members: 1, workspaces: 0, agents: 0, apps: [], meters: [] } } },
  "GET /v1/tenants/t1/security-policy": { body: { tenant_id: "t1", require_mfa: false, session_max_age: null, idle_timeout: null, allowed_email_domains: [], ip_allowlist: [], version: 1, updated_at: null } },
  "GET /v1/apps": none,
  "GET /v1/tenants/t1/portal": { body: { tenant_id: "t1", mode: "builtin", address: "https://x/portal/o/acme", logo: null, accent: null, welcome: null, support_url: null, send_members: false, version: 1 } },
});

const settled = async (calls: string[]) => {
  let seen = -1;
  await waitFor(
    () => {
      const now = calls.length;
      const was = seen;
      seen = now;
      expect(now).toBe(was);
    },
    { interval: 60 },
  );
};

beforeEach(() => localStorage.clear());

// whether the assistant is on is the shell's question, asked beside any page of an organisation: not one a loader asks
const pageCalls = (calls: string[], from: number) => calls.slice(from).filter((c) => !c.startsWith("GET /v1/assistant?"));

const pages = ["members", "invitations", "apps", "workspaces", "roles", "agents", "audit", "scim", "sso", "settings"] as const;

describe.each(["owner", "member"] as const)("a %s's loaders", (role) => {
  it.each(pages)("ask for all that %s reads first, and nothing a role may not", async (page) => {
    const view = renderPortal("/account", tenantRoutes(role), {}, { prefetch: true });
    await screen.findByRole("heading", { level: 1, name: "My account" });
    await settled(view.calls);
    const before = view.calls.length;
    await view.router.preloadRoute({ to: `/t/$tid/${page}`, params: { tid: "t1" } });
    await settled(view.calls);
    const ahead = view.calls.slice(before);
    const mark = view.calls.length;
    await view.router.navigate({ to: `/t/$tid/${page}`, params: { tid: "t1" } });
    await screen.findByRole("heading", { level: 1 });
    await settled(view.calls);
    // the list of members is as long as the organisation is large: asked for, once, when its page opens
    expect(pageCalls(view.calls, mark)).toEqual(page === "members" ? ["GET /v1/tenants/t1/members?limit=50&count=true"] : []);
    expect(ahead.filter((c) => /\/(members|grants)\b/.test(c))).toEqual([]);
    const managed = ["invitations", "agents", "audit", "scim", "sso", "settings"];
    if (role === "member" && managed.includes(page)) expect(ahead).toEqual([]);
    // no identity provider is connected: …/sso would answer 404, which a hovered link must not bring about
    expect(view.calls.filter((c) => c.endsWith("/sso"))).toEqual([]);
  });
});

describe.each(["owner", "member"] as const)("the loader ahead of a %s's organisation home", (role) => {
  it("asks for all the page reads first, and nothing a role may not", async () => {
    const view = renderPortal("/account", tenantRoutes(role), {}, { prefetch: true });
    await screen.findByRole("heading", { level: 1, name: "My account" });
    await settled(view.calls);
    const before = view.calls.length;
    await view.router.preloadRoute({ to: "/t/$tid", params: { tid: "t1" } });
    await settled(view.calls);
    const ahead = view.calls.slice(before);
    const mark = view.calls.length;
    await view.router.navigate({ to: "/t/$tid", params: { tid: "t1" } });
    await screen.findByRole("heading", { level: 1, name: "Acme" });
    await settled(view.calls);
    // the launcher follows role changes, so it is read again whenever it is shown
    expect(pageCalls(view.calls, mark).filter((c) => !c.endsWith("/launcher"))).toEqual([]);
    const managed = /\/(invitations|workspaces|audit|entitlements|domains|support-access|sso)\b/;
    if (role === "member") expect(ahead.filter((c) => managed.test(c))).toEqual([]);
    else expect(ahead.some((c) => c.includes("/audit?limit=5"))).toBe(true);
  });
});

describe("the loader ahead of a filtered audit log", () => {
  it("asks for the events the link shows, and only those", async () => {
    const view = renderPortal("/account", tenantRoutes("owner"), {}, { prefetch: true });
    await screen.findByRole("heading", { level: 1, name: "My account" });
    await settled(view.calls);
    const before = view.calls.length;
    const to = { to: "/t/$tid/audit", params: { tid: "t1" }, search: { actor: "ann@acme.test", from: "2026-03-01" } } as const;
    await view.router.preloadRoute(to);
    await settled(view.calls);
    const lists = view.calls.slice(before).filter((c) => c.startsWith("GET /v1/tenants/t1/audit?"));
    expect(lists).toHaveLength(1);
    expect(lists[0]).toContain("actor=ann%40acme.test&from=");
    const mark = view.calls.length;
    await view.router.navigate(to);
    await screen.findByRole("heading", { level: 1 });
    await settled(view.calls);
    expect(pageCalls(view.calls, mark)).toEqual([]);
  });
});

describe("the loaders ahead of an operator's page", () => {
  const operator: Routes = {
    ...signedIn(null, true),
    "GET /admin/v1/stats": { body: { tenants: { total: 0 }, users: { total: 0 }, apps: { total: 0, items: [] } } },
    "GET /admin/v1/tenants": none,
    "GET /admin/v1/users": none,
    "GET /admin/v1/plans": none,
    "GET /admin/v1/service-instances": none,
    "GET /admin/v1/audit": none,
    "GET /admin/v1/assistant": { body: { enabled: false, provider: "", base_url: "", model: "", effort: "", refusal_fallback: null, label: "", level: "", tenant_default: "", api_key_set: false, version: 0, status: "off", model_is_local: false, usage_today: { turns: 0, tool_calls: 0, input_tokens: 0, output_tokens: 0 }, daily_token_budget: 0 } },
    "GET /v1/apps": none,
  };
  it.each(["", "/tenants", "/deletions", "/users", "/apps", "/plans", "/services", "/assistant", "/audit"])("ask for what /operator%s asks for", async (page) => {
    const view = renderPortal("/account", operator, {}, { prefetch: true });
    await screen.findByRole("heading", { level: 1, name: "My account" });
    await settled(view.calls);
    await view.router.preloadRoute({ to: `/operator${page}` as "/operator" });
    await settled(view.calls);
    const mark = view.calls.length;
    await view.router.navigate({ to: `/operator${page}` as "/operator" });
    await screen.findByRole("heading", { level: 1 });
    await settled(view.calls);
    expect(view.calls.slice(mark)).toEqual([]);
  });

  it.each([
    ["/operator/tenants", { q: "acme", status: "suspended" }, "/admin/v1/tenants?q=acme&status=suspended"],
    ["/operator/users", { q: "ann" }, "/admin/v1/users?q=ann&limit="],
    ["/operator/audit", { action: "tenant.", from: "2026-03-01" }, "/admin/v1/audit?tenant=installation&limit=50&include=names&action=tenant.&from="],
  ])("ask for the filtered list ahead of a filtered link to %s, and only that", async (to, search, asked) => {
    const view = renderPortal("/account", operator, {}, { prefetch: true });
    await screen.findByRole("heading", { level: 1, name: "My account" });
    await settled(view.calls);
    const before = view.calls.length;
    await view.router.preloadRoute({ to: to as "/operator", search: search as never });
    await settled(view.calls);
    const lists = view.calls.slice(before).filter((c) => c.startsWith(`GET ${to.replace("/operator", "/admin/v1")}`));
    expect(lists).toHaveLength(1);
    expect(lists[0]).toContain(asked);
    const mark = view.calls.length;
    await view.router.navigate({ to: to as "/operator", search: search as never });
    await screen.findByRole("heading", { level: 1 });
    await settled(view.calls);
    expect(view.calls.slice(mark)).toEqual([]);
  });

  it("asks nothing of /admin/v1 for anyone else", async () => {
    const view = renderPortal("/account", signedIn("owner"), {}, { prefetch: true });
    await screen.findByRole("heading", { level: 1, name: "My account" });
    await view.router.preloadRoute({ to: "/operator/tenants" });
    await settled(view.calls);
    expect(view.calls.filter((c) => c.includes("/admin/v1"))).toEqual([]);
  });
});
