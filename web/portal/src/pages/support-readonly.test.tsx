// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// An operator with support access reads these pages and is offered no change on them; an admin is.
import { fireEvent, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { invitationsRoute, renderPortal, signedIn, type Routes } from "../test/harness";

const app = { id: "a1", slug: "notes", name: "Notes", status: "active", version: 1, manifest: { slug: "notes", name: "Notes" } };
const routes = (operator: boolean): Routes => ({
  ...signedIn(operator ? null : "admin", operator),
  "GET /v1/tenants/t1/agents": { body: { items: [{ id: "g1", tenant_id: "t1", name: "bot", kind: "agent", client_id: "agent-1", status: "active", version: 1, grants: [] }] } },
  "GET /v1/tenants/t1/invitations": invitationsRoute([{ id: "i1", tenant_id: "t1", email: "bob@acme.test", tenant_role: "member", app_roles: [], collections: ["c1"], state: "pending", sent_count: 1, created_at: "2026-12-20T00:00:00Z", expires_at: "2027-12-20T00:00:00Z" }]),
  "GET /v1/tenants/t1/signup-links": { body: { items: [] } },
  "GET /v1/tenants/t1/support-access": { body: { items: [] } },
  "GET /v1/tenants/t1/apps": { body: { items: [{ app: "notes", status: "enabled" }] } },
  "GET /v1/tenants/t1/workspaces": { body: { items: [] } },
  "GET /v1/apps": { body: { items: [app] } },
  "GET /v1/apps/notes/roles": { body: { items: [{ name: "reader", permissions: [] }] } },
  "GET /v1/tenants/t1/role-collections": { body: { items: [] } },
  "GET /v1/tenants/t1/role-collections/c1": { body: { id: "c1", tenant_id: "t1", name: "Readers", description: "", items: [{ app: "notes", role: "reader" }], on_join: true, people: 1, state: "ready", version: 1 } },
  "GET /v1/tenants/t1/role-collections/c1/assignments": {
    body: {
      items: [
        { id: "x1", subject: "user", user_id: "u2", display_name: "Bob", email: "bob@acme.test", source: "manual", created_at: "2026-12-20T00:00:00Z" },
        { id: "x2", subject: "group", group: "Eng", source: "manual", created_at: "2026-12-20T00:00:00Z" },
      ],
    },
  },
});

describe.each([
  ["an operator with support access", true],
  ["an admin", false],
])("%s", (_who, operator) => {
  const offered = (name: RegExp | string) => {
    const found = screen.queryAllByRole("button", { name });
    if (operator) expect(found).toEqual([]);
    else expect(found.length).toBeGreaterThan(0);
  };

  it("on Agents", async () => {
    renderPortal("/t/t1/agents", routes(operator));
    await screen.findByText("bot");
    for (const name of ["Change roles", "Rotate", "Deactivate", "More actions for bot"]) offered(name);
    expect(screen.getByRole("button", { name: "Activity" })).toBeTruthy(); // reading is for both
    if (operator) return;
    fireEvent.click(screen.getByRole("button", { name: "More actions for bot" }));
    expect(screen.getByRole("menuitem", { name: "Delete" })).toBeTruthy();
  });

  it("on Invitations", async () => {
    renderPortal("/t/t1/invitations", routes(operator));
    await screen.findByText("bob@acme.test");
    for (const name of ["Resend", "Revoke"]) offered(name);
  });

  it("on a role collection", async () => {
    renderPortal("/t/t1/collections/c1", routes(operator));
    expect(await screen.findByRole("checkbox", { name: "reader" })).toHaveProperty("disabled", operator);
  });

  it("on its people, groups and use", async () => {
    const { router } = renderPortal("/t/t1/collections/c1?tab=people", routes(operator));
    await screen.findByText("Bob");
    offered("Add people");
    offered("Remove Bob");
    expect(screen.queryAllByRole("checkbox", { name: "Select Bob" })).toHaveLength(operator ? 0 : 1);
    await router.navigate({ to: "/t/$tid/collections/$id", params: { tid: "t1", id: "c1" }, search: { tab: "groups" } });
    await screen.findByText("Eng");
    offered("Add group");
    offered("Remove");
    await router.navigate({ to: "/t/$tid/collections/$id", params: { tid: "t1", id: "c1" }, search: { tab: "used" } });
    expect(await screen.findByRole("switch", { name: "Give to everyone who joins" })).toHaveProperty("disabled", operator);
  });
});
