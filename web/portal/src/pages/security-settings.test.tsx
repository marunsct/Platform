// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The security and settings pages: changes shown before the server answers (and undone when it refuses), the audit
// log's view and filters in the address, a long log, and how often destinations are looked at.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, onTestFinished } from "vitest";
import { keys } from "../app/queries";
import { problem, renderPortal, signedIn, type Reply, type Routes } from "../test/harness";
import { sinkInterval } from "./AuditSinks";

const refused = problem(500, "internal", "something broke");

/**
 * A page whose change the server refuses. `during` is what the cache held when the request reached the server.
 */
function refusing(path: string, routes: Routes, change: string, key: readonly unknown[]) {
  const seen: { during?: unknown } = {};
  let view: ReturnType<typeof renderPortal> | undefined;
  const reply = (): Reply => {
    seen.during = view!.qc.getQueryData(key);
    return refused;
  };
  view = renderPortal(path, { ...routes, [change]: reply });
  return { view, seen };
}

const items = (list: unknown[]) => ({ body: { items: list } });

describe("a destination that cannot be paused", () => {
  const sink = { id: "k1", url: "https://siem.test/hook", status: "active", cursor: 1, attempts: 0, next_attempt_at: "2026-01-01T00:00:00Z", last_status: 200, last_error: null, delivered: 1, created_at: "2026-01-01T00:00:00Z" };

  it("shows as paused at once, then as it was, with the reason", async () => {
    const { seen } = refusing(
      "/t/t1/audit?view=destinations",
      { ...signedIn("owner"), "GET /v1/tenants/t1/audit/sinks": items([sink]) },
      "PATCH /v1/tenants/t1/audit/sinks/k1",
      keys.auditSinks("t1"),
    );
    const row = await screen.findByRole("row", { name: /siem.test/ });
    fireEvent.click(within(row).getByRole("button", { name: "Pause" }));
    await screen.findByText("Couldn't change the destination");
    expect(seen.during).toMatchObject([{ status: "disabled" }]);
    await waitFor(() => expect(within(screen.getByRole("row", { name: /siem.test/ })).getByRole("button", { name: "Pause" })).toBeTruthy());
  });

  it("is looked at often only while something is happening", () => {
    const now = Date.parse("2026-02-01T00:00:00Z");
    expect(sinkInterval([sink as never], false, now)).toBe(30_000);
    expect(sinkInterval([sink as never], true, now)).toBe(5_000);
    expect(sinkInterval([{ ...sink, status: "failing" } as never], false, now)).toBe(5_000);
    expect(sinkInterval([{ ...sink, created_at: "2026-01-31T23:59:00Z" } as never], false, now)).toBe(5_000);
    expect(sinkInterval([{ ...sink, status: "disabled", last_error: "x" } as never], false, now)).toBe(30_000);
  });
});

describe("directory sync changes the server refuses", () => {
  const mapping = { id: "m1", group: "Engineering", app: "canvas", role: "editor" };
  const token = { id: "k1", name: "Okta", prefix: "mscim_ab", created_at: "2026-01-01T00:00:00Z" };
  const routes: Routes = {
    ...signedIn("owner"),
    "GET /v1/tenants/t1/scim/tokens": { body: { scim_base_url: "https://x/scim", items: [token] } },
    "GET /v1/tenants/t1/scim/group-mappings": items([mapping]),
    "GET /v1/tenants/t1/apps": items([]),
  };

  it("puts a removed mapping back", async () => {
    const { seen } = refusing("/t/t1/scim", routes, "DELETE /v1/tenants/t1/scim/group-mappings/m1", keys.groupMappings("t1"));
    const row = await screen.findByRole("row", { name: /Engineering/ });
    fireEvent.click(within(row).getByRole("button", { name: "Remove" }));
    fireEvent.click(screen.getByRole("button", { name: "Remove mapping" }));
    await screen.findByText("Couldn't remove");
    expect(seen.during).toEqual([]);
    expect(await screen.findByRole("row", { name: /Engineering/ })).toBeTruthy();
  });

  it("puts a revoked token back", async () => {
    const { seen } = refusing("/t/t1/scim", routes, "DELETE /v1/tenants/t1/scim/tokens/k1", keys.scimTokens("t1"));
    const row = await screen.findByRole("row", { name: /Okta/ });
    fireEvent.click(within(row).getByRole("button", { name: "Revoke" }));
    fireEvent.click(screen.getAllByRole("button", { name: "Revoke" }).at(-1)!);
    await screen.findByText("Couldn't revoke");
    expect(seen.during).toMatchObject({ items: [] });
    expect(await screen.findByRole("row", { name: /Okta/ })).toBeTruthy();
  });
});

describe("an answer to a support request that the server refuses", () => {
  const request = (state: string) => ({ id: "s1", tenant_id: "t1", operator_id: "u1", operator_email: "op@host.test", reason: "ticket 7", duration_minutes: 30, state, auto_approved: false, requested_at: "2026-01-01T00:00:00Z", decided_by: null, expires_at: state === "active" ? "2099-01-01T00:00:00Z" : null, ended_by: null, last_used_at: null, uses: 0 });

  it.each([
    ["pending", "Approve", "approve", "active"],
    ["pending", "Deny", "deny", "denied"],
    ["active", "Revoke", "revoke", "revoked"],
  ])("from %s, %s: shown at once, then undone", async (from, button, action, to) => {
    const { seen } = refusing(
      "/t/t1/settings",
      { ...signedIn("owner"), "GET /v1/tenants/t1/support-access": items([request(from)]) },
      `POST /v1/tenants/t1/support-access/s1:${action}`,
      keys.supportAccess("t1"),
    );
    const row = await screen.findByRole("row", { name: /op@host.test/ });
    fireEvent.click(within(row).getByRole("button", { name: button }));
    await screen.findByText("Couldn't answer the request");
    expect(seen.during).toMatchObject([{ state: to }]);
    await waitFor(() => expect(within(screen.getByRole("row", { name: /op@host.test/ })).getByText(from)).toBeTruthy());
  });
});

describe("the audit log's address", () => {
  const event = (id: number) => ({ id, seq: id, time: "2026-01-01T00:00:00Z", actor: { kind: "user", email: "ann@acme.test" }, action: "membership.added", target: `tenants/t1/members/u${id}`, hash: `h${id}`, data: { user_id: `u${id}`, tenant_role: "member", display_name: `Person ${id}` } });
  const routes: Routes = { ...signedIn("owner"), "GET /v1/tenants/t1/audit": items([event(1)]), "GET /v1/tenants/t1/audit/sinks": items([]) };

  it("keeps the filters and the view, and reading it again keeps them", async () => {
    const { router, calls } = renderPortal("/t/t1/audit?actor=ann%40acme.test&from=2026-03-01", routes);
    expect(((await screen.findByLabelText("Filter by actor")) as HTMLInputElement).value).toBe("ann@acme.test");
    expect((screen.getByLabelText("From") as HTMLInputElement).value).toBe("2026-03-01");
    await waitFor(() => expect(calls.some((c) => c.includes("actor=ann%40acme.test&from="))).toBe(true));
    const agents = "agent.,assistant.,outside_client.";
    fireEvent.change(screen.getByLabelText("What"), { target: { value: agents } });
    await waitFor(() => expect(router.state.location.search).toMatchObject({ action: agents, actor: "ann@acme.test" }));
    fireEvent.click(screen.getByRole("tab", { name: "Streaming destinations" }));
    await screen.findByText("No destinations");
    expect(router.state.location.search).toMatchObject({ view: "destinations", action: agents });
    fireEvent.click(screen.getByRole("tab", { name: "Events" }));
    await screen.findByRole("button", { name: /added Person 1 as member/ });
    fireEvent.click(screen.getByRole("button", { name: "Clear" }));
    await waitFor(() => expect(router.state.location.search).toEqual({}));
  });

  it("puts only the rows near the window in the document beyond 200 events", async () => {
    // jsdom lays nothing out: give every element a row's height
    Object.defineProperty(HTMLElement.prototype, "offsetHeight", { configurable: true, get: () => 48 });
    onTestFinished(() => void delete (HTMLElement.prototype as { offsetHeight?: number }).offsetHeight);
    renderPortal("/t/t1/audit", { ...routes, "GET /v1/tenants/t1/audit": items(Array.from({ length: 250 }, (_, i) => event(i + 1))) });
    await screen.findByText("ann@acme.test added Person 1 as member.");
    const rows = screen.getAllByRole("button", { name: /added Person \d+ as member/ }).length;
    expect(rows).toBeGreaterThan(0);
    expect(rows).toBeLessThan(100);
  });
});

describe("an operator's own support access", () => {
  const request = { id: "s1", tenant_id: "t1", operator_id: "u1", operator_email: "ann@acme.test", reason: "ticket 7", duration_minutes: 30, state: "pending", auto_approved: false, requested_at: new Date().toISOString(), decided_by: null, expires_at: null, ended_by: null, last_used_at: null, uses: 0 };

  it("says a waiting request was withdrawn", async () => {
    let state = "pending";
    renderPortal("/operator/tenants/t1", {
      ...signedIn(null, true),
      "GET /admin/v1/tenants/t1/support-access": () => items([{ ...request, state }]),
      "POST /admin/v1/tenants/t1/support-access/s1:end": () => {
        state = "ended";
        return { body: { ...request, state } };
      },
    });
    const section = await screen.findByRole("region", { name: "Support access" });
    fireEvent.click(await within(section).findByRole("button", { name: /withdraw/i }));
    const dialog = screen.queryByRole("dialog");
    if (dialog) fireEvent.click(within(dialog).getAllByRole("button").at(-1)!);
    await screen.findByText("Request withdrawn");
  });
});
