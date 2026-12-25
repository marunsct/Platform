// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Enabling an app asks who gets its default role: nobody at the start, and the choice is sent with the request.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { membersRoute, problem, renderPortal, signedIn, type Reply, type Routes } from "../test/harness";

const items = (...list: unknown[]): Reply => ({ body: { items: list } });
const app = (slug: string, name: string, default_role: string) => ({ id: `id-${slug}`, slug, name, client_id: "", status: "active", version: 1, manifest: { slug, name, default_role, tenancy: { workspace_scoped: false } } });
const has = (slug: string, status = "enabled", more: object = {}) => ({ tenant_id: "t1", app_id: `id-${slug}`, app: slug, status, version: 1, ...more });
const role = (name: string, permissions: string[], is_default = false) => ({ app: "notes", name, description: null, permissions, is_default, origin: "manifest", edited: false, version: 1 });
const member = (id: string, status = "active") => ({ user_id: id, email: `${id}@acme.test`, display_name: id, tenant_role: "member", status, kind: "human" });
const everyone = { id: "c1", tenant_id: "t1", name: "Everyone", description: "", on_join: true, state: "ready", items: [{ app: "wiki", role: "viewer", workspace_id: null, full_access: false }], people: 12, groups: 0, version: 1, created_at: "2026-01-01T00:00:00Z" };

let sent: unknown[];
const routes = (over: Routes = {}): Routes => ({
  ...signedIn("owner"),
  "GET /v1/apps": items(app("notes", "Notes", "reader"), app("wiki", "Wiki", "viewer")),
  "GET /v1/apps/notes/roles": items(role("editor", ["*"]), role("reader", ["note.read"], true)),
  "GET /v1/tenants/t1/apps": items(has("notes", "disabled"), has("wiki")),
  "GET /v1/tenants/t1/members": membersRoute([member("a"), member("b"), member("c", "deactivated")]),
  "GET /v1/tenants/t1/role-collections": items(),
  "GET /v1/tenants/t1/grants": items(),
  "GET /v1/tenants/t1/workspaces": items(),
  "GET /v1/tenants/t1/bindings": items(),
  "GET /v1/tenants/t1/launcher": items(),
  "PUT /v1/tenants/t1/apps/notes": (body) => {
    sent.push(body);
    const mode = (body as { default_role?: string } | undefined)?.default_role;
    return { body: has("notes", "enabled", mode ? { default_role: { mode, role: "reader", collection_id: "c1", people: 2, applying: false } } : {}) };
  },
  ...over,
});

async function open(over: Routes = {}) {
  const view = renderPortal("/t/t1/apps", routes(over));
  const card = await screen.findByRole("region", { name: "Notes" });
  fireEvent.click(within(card).getByRole("button", { name: "Enable" }));
  const dialog = within(await screen.findByRole("dialog", { name: "Enable Notes" }));
  return { ...view, dialog, card };
}
const radio = (dialog: ReturnType<typeof within>, name: RegExp) => dialog.getByRole("radio", { name }) as HTMLInputElement;

beforeEach(() => {
  localStorage.clear();
  sent = [];
});

describe("the dialog that enables an app", () => {
  it("starts on nobody and then sends no choice", async () => {
    const { dialog } = await open();
    expect(sent).toEqual([]);
    expect(radio(dialog, /^Nobody yet/).checked).toBe(true);
    dialog.getByRole("group", { name: 'Who gets the role "reader" in Notes?' });
    fireEvent.click(dialog.getByRole("button", { name: "Enable" }));
    await screen.findByText("Notes enabled");
    expect(sent).toEqual([undefined]);
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Enable Notes" })).toBeNull());
  });

  it("sends the choice and says how many got the role", async () => {
    const { dialog } = await open();
    await dialog.findByText("All 2 members can open Notes at once.");
    fireEvent.click(radio(dialog, /^Every member/));
    fireEvent.click(dialog.getByRole("button", { name: "Enable" }));
    await screen.findByText("reader given to 2 people");
    expect(sent).toEqual([{ default_role: "all_members" }]);
  });

  it("says who holds the collection already, and what else it gives every member", async () => {
    const { dialog } = await open({ "GET /v1/tenants/t1/role-collections": items(everyone) });
    await dialog.findByText(/The 12 people who hold the role collection Everyone get it too/);
    expect(dialog.queryByText(/They also get/)).toBeNull();
    fireEvent.click(radio(dialog, /^Every member/));
    dialog.getByText(/They also get what else the role collection Everyone holds: viewer in Wiki/);
  });

  it("offers a default role with full access to nobody", async () => {
    const { dialog } = await open({ "GET /v1/apps/notes/roles": items(role("reader", ["*"], true)) });
    await dialog.findByText("The default role of Notes holds every permission, so it is given to people one by one.");
    expect(radio(dialog, /^Everyone who joins/).disabled).toBe(true);
    expect(radio(dialog, /^Every member/).disabled).toBe(true);
  });

  it("stays, with the server's reason, when the choice is refused", async () => {
    const { dialog, card } = await open({
      "GET /v1/apps": items(app("notes", "Notes", "")),
      "GET /v1/tenants/t1/apps": items(),
      "PUT /v1/tenants/t1/apps/notes": problem(422, "default-role-full-access", 'The default role "admin" of Notes holds every permission.'),
    });
    dialog.getByRole("group", { name: "Who gets the default role of Notes?" });
    fireEvent.click(radio(dialog, /^Everyone who joins/));
    fireEvent.click(dialog.getByRole("button", { name: "Enable" }));
    expect((await dialog.findByRole("alert")).textContent).toContain('The default role "admin" of Notes');
    expect(within(card).queryByText("enabled")).toBeNull();
  });

  it("asks nothing when everyone who joins gets a role already", async () => {
    const { dialog } = await open({ "GET /v1/tenants/t1/apps": items(has("notes", "disabled", { everyone_role: { role: "reader", collection_id: "c1", collection: "Everyone" } })) });
    dialog.getByText(/Everyone who joins gets the role "reader" in Notes/);
    expect(dialog.queryByRole("radio")).toBeNull();
    fireEvent.click(dialog.getByRole("button", { name: "Enable" }));
    await screen.findByText("Notes enabled");
    expect(sent).toEqual([undefined]);
  });
});

it("an enabled app says what everyone who joins gets, and links to the collection", async () => {
  renderPortal("/t/t1/apps", routes({ "GET /v1/tenants/t1/apps": items(has("notes", "enabled", { everyone_role: { role: "reader", collection_id: "c1", collection: "Everyone" } })) }));
  const link = await screen.findByRole("link", { name: "everyone who joins gets reader" });
  expect(link.getAttribute("href")).toBe("/portal/t/t1/collections/c1");
});
