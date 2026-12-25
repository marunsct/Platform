// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// What an operator's action shows before the server answers, and takes back when it refuses (§8.3); the filters in the
// address; and where a manifest stops being JSON.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import type { QueryClient, QueryKey } from "@tanstack/react-query";
import { describe, expect, it } from "vitest";
import { whereJsonFails } from "../operator/json";
import { problem, renderPortal, signedIn, type Reply } from "../test/harness";

/** Everything the cache held under a key, as read out by pick, without repeats. */
function watch<T>(qc: QueryClient, key: QueryKey, pick: (data: T) => string) {
  const seen: string[] = [];
  qc.getQueryCache().subscribe(() => {
    const data = qc.getQueryData<T>(key);
    if (data === undefined) return;
    const now = pick(data);
    if (seen.at(-1) !== now) seen.push(now);
  });
  return seen;
}

/** Answers once; later reads fail, so that only taking the change back can restore what was shown. */
function once(body: unknown): () => Reply {
  let n = 0;
  return () => (n++ === 0 ? { body } : problem(500, "internal", "no"));
}

const refused = problem(409, "conflict", "not now");
const tenant = { id: "t9", slug: "acme", name: "Acme", kind: "company", status: "active", plan: "team", data_mode_default: "shared", version: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" };
const button = (name: string) => screen.getByRole("button", { name });

describe("an operator's change that the server refuses", () => {
  it.each([
    ["Suspend", "Suspend organisation", "active", "suspended", "suspend", "Couldn't suspend Acme"],
    ["Resume", "Resume organisation", "suspended", "active", "resume", "Couldn't resume Acme"],
  ] as const)("%s: shows at once, then goes back with a toast", async (open, confirm, from, to, action, toast) => {
    const { qc } = renderPortal("/operator/tenants/t9", {
      ...signedIn(null, true),
      "GET /v1/tenants/t9": once({ ...tenant, status: from }),
      [`POST /admin/v1/tenants/t9:${action}`]: refused,
    });
    const seen = watch<{ status: string }>(qc, ["tenant", "t9"], (t) => t.status);
    fireEvent.click(await screen.findByRole("button", { name: open }));
    if (action === "suspend") fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "unpaid" } });
    fireEvent.click(button(confirm));
    await screen.findByText(toast);
    expect(seen.slice(-2)).toEqual([to, from]);
  });

  it("a plan change: names the new plan at once, then the old one, and keeps what was chosen", async () => {
    const entitlements = { tenant_id: "t9", plan: { id: "team", name: "Team" }, limits: {}, overrides: {}, usage: { members: 1, workspaces: 0, agents: 0, apps: [], meters: [] } };
    const { qc } = renderPortal("/operator/tenants/t9", {
      ...signedIn(null, true),
      "GET /v1/tenants/t9": { body: tenant },
      "GET /v1/tenants/t9/entitlements": { body: entitlements },
      "GET /admin/v1/plans": { body: { items: [{ id: "team", name: "Team", limits: {} }, { id: "gold", name: "Gold", limits: {} }] } },
      "PUT /admin/v1/tenants/t9/plan": refused,
    });
    fireEvent.click(await screen.findByRole("button", { name: "Change plan" }));
    await screen.findByRole("option", { name: "Gold" });
    const seen = watch<{ plan: { id: string } }>(qc, ["operator", "tenant", "t9", "entitlements"], (e) => e.plan.id);
    fireEvent.change(screen.getByLabelText("Plan"), { target: { value: "gold" } });
    fireEvent.click(button("Save"));
    await screen.findByText("Couldn't save the plan");
    expect(seen).toEqual(["gold", "team"]);
    expect(await screen.findByLabelText("Plan")).toHaveProperty("value", "gold");
  });

  it.each([
    ["Drain", "active", "draining"],
    ["Activate", "draining", "active"],
  ] as const)("%s an instance: the row changes at once and goes back", async (name, from, to) => {
    const instance = { id: "i1", kind: "valkey", name: "eu-1", host: "eu-1.internal", port: 6379, admin_user: "matura", sslmode: "require", region: "", dedicated: false, status: from };
    const { qc } = renderPortal("/operator/services", {
      ...signedIn(null, true),
      "GET /admin/v1/service-instances": once({ items: [instance] }),
      "PATCH /admin/v1/service-instances/i1": refused,
    });
    await screen.findByRole("row", { name: /eu-1/ });
    const seen = watch<{ status: string }[]>(qc, ["operator", "service-instances"], (l) => l[0]!.status);
    fireEvent.click(button(name));
    await screen.findByText("Couldn't change eu-1");
    expect(seen.slice(-2)).toEqual([to, from]);
  });

  it.each([
    ["Disable", "active", "disabled", "Couldn't disable the webhook"],
    ["Enable", "disabled", "active", "Couldn't enable the webhook"],
  ] as const)("%s a webhook: it changes at once and goes back", async (name, from, to, toast) => {
    const hook = { id: "h1", url: "https://notes.test/events", status: from, delivered: 0, dropped: 0, next_attempt_at: "2026-01-01T00:00:00Z", last_error: null, failed_at: null, failed_reason: null };
    const { qc } = renderPortal("/operator/apps/notes", {
      ...signedIn(null, true),
      "GET /v1/apps": { body: { items: [{ id: "a1", slug: "notes", name: "Notes", client_id: "notes", status: "active", version: 1, manifest: { slug: "notes", name: "Notes" } }] } },
      "GET /admin/v1/apps/notes/webhooks": once({ items: [hook] }),
      "PATCH /admin/v1/apps/notes/webhooks/h1": refused,
    });
    const group = await screen.findByRole("group", { name: hook.url });
    const seen = watch<{ status: string }[]>(qc, ["operator", "app", "notes", "webhooks"], (l) => l[0]!.status);
    fireEvent.click(within(group).getByRole("button", { name }));
    await screen.findByText(toast);
    expect(seen.slice(-2)).toEqual([to, from]);
  });
});

describe("the filters of the operator's lists", () => {
  it("are read from the address and cleared from it", async () => {
    const { calls, router } = renderPortal("/operator/tenants?q=acme&status=suspended", { ...signedIn(null, true), "GET /admin/v1/tenants": { body: { items: [] } } });
    await screen.findByText("No organisation matches");
    expect(screen.getByLabelText("Search organisations")).toHaveProperty("value", "acme");
    expect(screen.getByLabelText("Status")).toHaveProperty("value", "suspended");
    expect(calls).toContain("GET /admin/v1/tenants?q=acme&status=suspended");
    fireEvent.click(button("Clear"));
    await screen.findByText("No organisations yet");
    expect(router.state.location.search).toEqual({});
  });

  it("keep a user search in the address", async () => {
    const { router } = renderPortal("/operator/users", { ...signedIn(null, true), "GET /admin/v1/users": { body: { items: [] } } });
    fireEvent.change(await screen.findByLabelText("Search users"), { target: { value: "bob" } });
    await waitFor(() => expect(router.state.location.search).toEqual({ q: "bob" }));
  });
});

describe("a new tenant's address name", () => {
  it("is held to the stated rule as it is typed", async () => {
    renderPortal("/operator/tenants", { ...signedIn(null, true), "GET /admin/v1/tenants": { body: { items: [] } }, "GET /admin/v1/plans": { body: { items: [] } } });
    fireEvent.click(await screen.findByRole("button", { name: "New organisation" }));
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Acme" } });
    fireEvent.change(screen.getByLabelText("Owner's email"), { target: { value: "o@acme.test" } });
    expect(button("Create organisation")).toHaveProperty("disabled", false);
    fireEvent.change(screen.getByLabelText("Address name"), { target: { value: "acme-" } });
    expect(screen.getByRole("alert").textContent).toBe("3 to 40 lower-case letters, digits or hyphens.");
    expect(button("Create organisation")).toHaveProperty("disabled", true);
  });
});

describe("the dashboard", () => {
  it("lists what wants a look, with links", async () => {
    renderPortal("/operator", {
      ...signedIn(null, true),
      "GET /admin/v1/stats": { body: { tenants: { total: 1, suspended: 1 }, users: { total: 1 }, apps: { total: 0, items: [] } } },
      "GET /admin/v1/tenants": { body: { items: [{ ...tenant, status: "suspended" }] } },
    });
    const section = await screen.findByRole("region", { name: "Needs attention" });
    expect(within(section).getAllByRole("link", { name: "Acme" })[0]!.getAttribute("href")).toBe("/portal/operator/tenants/t9");
    expect(screen.getByRole("link", { name: "1 suspended" }).getAttribute("href")).toBe("/portal/operator/tenants?status=suspended");
  });
});

describe("where a text stops being JSON", () => {
  it.each([
    ["{ not json", 1, 3],
    ['{\n  "a": 1,\n}', 3, 1],
    ['{\n  "a" 1\n}', 2, 7],
    ["[1, 2", 1, 6],
    ['{"a": [true, null, -1.5e3, "x\\n"]} x', 1, 36],
  ])("%j", (text, line, column) => expect(whereJsonFails(text)).toEqual({ line, column }));

  it.each(['{"a":{"b":[]},"c":"d"}', "[]", " 1 "])("finds nothing in %j", (text) => expect(whereJsonFails(text)).toBeNull());
});

describe("the loaders of a record's page", () => {
  const none = { body: { items: [] } };
  const routes = {
    ...signedIn(null, true),
    "GET /v1/apps": { body: { items: [{ id: "a1", slug: "notes", name: "Notes", client_id: "notes", status: "active", version: 1, manifest: { slug: "notes", name: "Notes" } }] } },
    "GET /v1/tenants/t9": { body: tenant },
    "GET /v1/tenants/t9/entitlements": { body: { tenant_id: "t9", plan: null, limits: {}, overrides: {}, usage: { members: 1, workspaces: 0, agents: 0, apps: [], meters: [] } } },
    "GET /v1/tenants/t9/bindings": none,
    "GET /v1/tenants/t9/security-policy": { body: { require_mfa: false, ip_allowlist: [], allowed_email_domains: [], version: 1 } },
    "GET /admin/v1/tenants/t9/signup-links": { body: { active_links: 0, members: 0 } },
    "GET /admin/v1/tenants/t9/support-access": none,
    "GET /admin/v1/tenants": none,
    "GET /v1/apps/notes/roles": none,
    "GET /admin/v1/apps/notes/secrets": none,
    "GET /admin/v1/apps/notes/webhooks": none,
    "GET /admin/v1/apps/notes/data": none,
    "GET /admin/v1/apps/notes/isolation": none,
    "GET /admin/v1/data-runs": none,
  };
  const quiet = async (calls: string[]) => {
    let seen = -1;
    let same = 0;
    await waitFor(() => {
      same = calls.length === seen ? same + 1 : 0;
      seen = calls.length;
      expect(same).toBeGreaterThanOrEqual(3); // longer than a page part takes to load on a slow machine
    }, { interval: 200, timeout: 8_000 });
  };

  it.each([
    ["/operator/tenants/$tenantId", { tenantId: "t9" }, "Acme"],
    ["/operator/apps/$slug", { slug: "notes" }, "Notes"],
  ] as const)("ask for all that %s reads first", async (to, params, title) => {
    const view = renderPortal("/account", routes, {}, { prefetch: true });
    await screen.findByRole("heading", { level: 1, name: "My account" });
    await quiet(view.calls);
    await view.router.preloadRoute({ to, params } as never);
    await quiet(view.calls);
    const mark = view.calls.length;
    await view.router.navigate({ to, params } as never);
    await screen.findByRole("heading", { level: 1, name: title });
    await quiet(view.calls);
    expect(view.calls.slice(mark)).toEqual([]);
  });
});
