// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// An app the organisation never enabled is listed to its owners and admins by name alone: App access enables it and
// then has what giving its roles needs; the Roles page leaves it out.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { renderPortal, signedIn, type Routes } from "../test/harness";

const items = (...list: unknown[]) => ({ body: { items: list } });
const app = (slug: string, name: string, manifest: object) => ({ id: `id-${slug}`, slug, name, client_id: "", status: "active", version: 1, manifest: { slug, name, ...manifest } });
const byName = app("wiki", "Wiki", { default_role: "", tenancy: { workspace_scoped: false } });
const whole = app("wiki", "Wiki", { default_role: "reader", owner_role: "editor", tenancy: { workspace_scoped: false } });
const notes = app("notes", "Notes", { default_role: "viewer", owner_role: "admin", tenancy: { workspace_scoped: false } });
const has = (slug: string) => ({ tenant_id: "t1", app_id: `id-${slug}`, app: slug, status: "enabled", version: 1 });
const role = (slug: string, name: string) => ({ app: slug, name, description: null, permissions: [], is_default: false, origin: "manifest", edited: false, version: 1 });

const routes = (over: Routes = {}): Routes => ({
  ...signedIn("owner"),
  "GET /v1/apps": items(notes, byName),
  "GET /v1/apps/notes/roles": items(role("notes", "viewer")),
  "GET /v1/tenants/t1/apps": items(has("notes")),
  "GET /v1/tenants/t1/grants": items(),
  "GET /v1/tenants/t1/members": items(),
  "GET /v1/tenants/t1/workspaces": items(),
  "GET /v1/tenants/t1/bindings": items(),
  "GET /v1/tenants/t1/launcher": items(),
  ...over,
});

beforeEach(() => localStorage.clear());

describe("an app listed by name", () => {
  it("is enabled under App access, which then suggests its default role", async () => {
    let on = false;
    renderPortal("/t/t1/apps", routes({
      "GET /v1/apps": () => items(notes, on ? whole : byName),
      "GET /v1/apps/wiki/roles": items(role("wiki", "editor"), role("wiki", "reader")),
      "GET /v1/tenants/t1/apps": () => (on ? items(has("notes"), has("wiki")) : items(has("notes"))),
      "PUT /v1/tenants/t1/apps/wiki": () => {
        on = true;
        return { body: has("wiki") };
      },
    }));
    const card = await screen.findByRole("region", { name: "Wiki" });
    fireEvent.click(within(card).getByRole("button", { name: "Enable" }));
    fireEvent.click(within(await screen.findByRole("dialog", { name: "Enable Wiki" })).getByRole("button", { name: "Enable" }));
    await within(card).findByText(/Owners act as/);
    fireEvent.click(within(card).getByRole("button", { name: "Grant role" }));
    const dialog = await screen.findByRole("dialog", { name: "Grant a role in Wiki" });
    await waitFor(() => expect(within(dialog).getByLabelText("Role")).toHaveProperty("value", "reader"));
  });

  it("is not on the Roles page", async () => {
    const { calls } = renderPortal("/t/t1/roles?app=wiki", routes());
    await screen.findByText("viewer");
    await waitFor(() => expect(screen.queryByRole("tab", { name: /Wiki/ })).toBeNull());
    await screen.findByRole("tab", { name: "Notes" });
    expect(screen.queryByText(/not found/i)).toBeNull();
    expect(calls).toContain("GET /v1/apps/notes/roles");
  });
});
