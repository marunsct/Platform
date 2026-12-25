// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Creating an agent: its roles go in the same request, and the credentials come with the request that gets a token.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { problem, renderPortal, signedIn, type Reply, type Routes } from "../test/harness";

const TOKEN_URL = "https://id.example.com/realms/matura/protocol/openid-connect/token";
const SECRET = "kq7secret";

const items = (...list: unknown[]): Reply => ({ body: { items: list } });
const app = (slug: string, name: string, workspace_scoped = false) => ({ id: `id-${slug}`, slug, name, client_id: "", status: "active", version: 1, manifest: { slug, name, default_role: "reader", owner_role: "keeper", tenancy: { workspace_scoped } } });
const has = (slug: string, status = "enabled") => ({ tenant_id: "t1", app_id: `id-${slug}`, app: slug, status, version: 1 });
const role = (name: string, permissions: string[]) => ({ name, description: null, permissions, is_default: false, origin: "manifest", edited: false, version: 1 });
const grant = (slug: string, name: string, more: object = {}) => ({ id: `g-${slug}`, tenant_id: "t1", app_id: `id-${slug}`, app: slug, workspace_id: null, subject_type: "user", subject_id: "a1", role: name, status: "active", version: 1, ...more });
const agent = (grants: unknown[] = []) => ({ id: "a1", name: "Report bot", kind: "agent", client_id: "agent-3f9c", status: "active", version: 1, grants });

let sent: unknown[];
const routes = (over: Routes = {}): Routes => ({
  ...signedIn("owner"),
  "GET /v1/apps": items(app("canvas", "Canvas"), app("notes", "Notes"), app("wiki", "Wiki")),
  "GET /v1/apps/canvas/roles": items(role("keeper", ["canvas.all"]), role("runner", ["run.start"])),
  "GET /v1/apps/notes/roles": items(role("everything", ["*"]), role("reader", ["note.read"])),
  "GET /v1/tenants/t1/apps": items(has("canvas"), has("notes"), has("wiki", "disabled")),
  "GET /v1/tenants/t1/agents": items(),
  "POST /v1/tenants/t1/agents": (body) => {
    sent.push(body);
    const grants = ((body as { grants?: { app: string; role: string }[] }).grants ?? []).map((g) => grant(g.app, g.role));
    return { status: 201, body: { ...agent(grants), client_secret: SECRET, token_endpoint: TOKEN_URL } };
  },
  ...over,
});

async function open(over: Routes = {}) {
  const view = renderPortal("/t/t1/agents", routes(over));
  fireEvent.click((await screen.findAllByRole("button", { name: "New agent" }))[0]!);
  const dialog = within(await screen.findByRole("dialog", { name: "New service account or agent" }));
  fireEvent.change(dialog.getByLabelText("Name"), { target: { value: "Report bot" } });
  return { ...view, dialog };
}
const choose = (select: HTMLElement, value: string) => fireEvent.change(select, { target: { value } });
const credentials = async () => within(await screen.findByRole("dialog", { name: "Credentials for Report bot" }));

/** Rotates the secret of an agent that holds these roles. */
async function rotate(grants: unknown[], over: Routes = {}) {
  const view = renderPortal("/t/t1/agents", routes({
    "GET /v1/tenants/t1/agents": items(agent(grants)),
    "POST /v1/tenants/t1/agents/a1:rotate-secret": { body: { ...agent(grants), client_secret: SECRET, token_endpoint: TOKEN_URL } },
    ...over,
  }));
  fireEvent.click(await screen.findByRole("button", { name: "Rotate" }));
  fireEvent.click(screen.getByRole("button", { name: "Rotate secret" }));
  return { ...view, dialog: await credentials() };
}

beforeEach(() => {
  sent = [];
});

describe("the roles of a new agent", () => {
  it("go in the request that creates it, and an app left on No role is not named", async () => {
    const { dialog } = await open();
    const canvas = (await dialog.findByRole("combobox", { name: "Role in Canvas" })) as HTMLSelectElement;
    expect(canvas.value).toBe("");
    expect(within(canvas).getByRole("option", { name: "No role" })).toBeTruthy();
    expect(dialog.queryByRole("combobox", { name: "Role in Wiki" })).toBeNull(); // not enabled here
    await dialog.findByRole("option", { name: "runner" });
    choose(canvas, "runner");
    fireEvent.click(dialog.getByRole("button", { name: "Create" }));
    await credentials();
    expect(sent).toEqual([{ kind: "agent", name: "Report bot", grants: [{ app: "canvas", role: "runner" }] }]);
  });

  it("send nothing when none is chosen", async () => {
    const { dialog } = await open();
    await dialog.findByRole("combobox", { name: "Role in Canvas" });
    fireEvent.click(dialog.getByRole("button", { name: "Create" }));
    await credentials();
    expect(sent).toEqual([{ kind: "agent", name: "Report bot" }]);
  });

  it("say which one holds every permission", async () => {
    const { dialog } = await open();
    const notes = await dialog.findByRole("combobox", { name: "Role in Notes" });
    await dialog.findByRole("option", { name: "everything" });
    choose(notes, "reader");
    expect(dialog.queryByText("holds every permission")).toBeNull();
    choose(notes, "everything");
    expect(notes.getAttribute("aria-describedby")).toBe(dialog.getByText("holds every permission").id);
    choose(notes, "");
    choose(dialog.getByRole("combobox", { name: "Role in Canvas" }), "keeper"); // the app's owner role
    expect(dialog.getByText("holds every permission")).toBeTruthy();
  });

  it("apply in the whole organisation, which an app with workspaces makes worth saying", async () => {
    const words = /A role chosen here applies in the whole organisation/;
    const { dialog, unmount } = await open();
    await dialog.findByRole("combobox", { name: "Role in Canvas" });
    expect(dialog.queryByText(words)).toBeNull();
    unmount();
    const scoped = await open({ "GET /v1/apps": items(app("canvas", "Canvas", true), app("notes", "Notes")) });
    expect(await scoped.dialog.findByText(words)).toBeTruthy();
  });

  it("cannot be given while no app is enabled", async () => {
    const { dialog } = await open({ "GET /v1/tenants/t1/apps": items(has("canvas", "disabled")) });
    expect(await dialog.findByText(/No app is enabled yet, so there is no role to give\./)).toBeTruthy();
    expect(dialog.getByRole("link", { name: "App access" }).getAttribute("href")).toContain("/t/t1/apps");
  });

  it("stay chosen when the server refuses, which the dialog says", async () => {
    const { dialog } = await open({ "POST /v1/tenants/t1/agents": problem(403, "forbidden", "You cannot give the role runner.") });
    await dialog.findByRole("option", { name: "runner" });
    const canvas = dialog.getByRole("combobox", { name: "Role in Canvas" }) as HTMLSelectElement;
    choose(canvas, "runner");
    fireEvent.click(dialog.getByRole("button", { name: "Create" }));
    expect((await dialog.findByRole("alert")).textContent).toContain("You cannot give the role runner.");
    expect(canvas.value).toBe("runner");
  });
});

describe("the request that gets a token", () => {
  // without matura_app maturad takes the one app the agent has roles in
  const block = (named = "") => `curl -s ${TOKEN_URL} \\\n  -d grant_type=client_credentials \\\n  -d client_id=agent-3f9c \\\n  -d client_secret=${SECRET}${named && ` \\\n  -d matura_app=${named}`}`;

  it("is filled in with the new agent's values, and copied whole", async () => {
    const writeText = vi.fn(async () => {});
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    try {
      const { dialog } = await open();
      await dialog.findByRole("option", { name: "runner" });
      choose(dialog.getByRole("combobox", { name: "Role in Canvas" }), "runner");
      fireEvent.click(dialog.getByRole("button", { name: "Create" }));
      const shown = await credentials();
      const code = await shown.findByLabelText("Token request");
      expect(code.textContent).toBe(block());
      expect(shown.getByText(/It contains the secret\./)).toBeTruthy();
      expect(shown.getByText(/Authorization: Bearer/)).toBeTruthy();
      fireEvent.click(shown.getByRole("button", { name: "Copy the token request" }));
      await waitFor(() => expect(writeText).toHaveBeenCalledWith(block()));
    } finally {
      Reflect.deleteProperty(navigator, "clipboard");
    }
  });

  it("names the app by its client id where that is known, and leaves nothing in it to the shell", async () => {
    const { dialog } = await rotate([grant("notes", "reader")], { "GET /v1/apps": items({ ...app("notes", "Notes"), client_id: "https://notes.test/$(id)'&x" }) });
    expect((await dialog.findByLabelText("Token request")).textContent).toBe(block("https%3A%2F%2Fnotes.test%2F%24%28id%29%27%26x"));
    expect(dialog.queryByText(/unknown_audience/)).toBeNull();
  });

  it("is there after the secret was rotated, for an app that is enabled here", async () => {
    const { dialog } = await rotate([grant("wiki", "reader"), grant("notes", "reader")]); // wiki is disabled
    expect((await dialog.findByLabelText("Token request")).textContent).toBe(block("notes"));
    // people who are not operators are not told an app's client id, which need not be its slug
    expect(dialog.getByText(/unknown_audience/)).toBeTruthy();
  });

  it("is not offered to an agent without a role", async () => {
    const { dialog } = await rotate([]);
    expect(await dialog.findByText("It has no role yet, so a token would open nothing. Give it a role through the API, or delete it and create it again with one.")).toBeTruthy();
    expect(dialog.queryByLabelText("Token request")).toBeNull();
  });

  it("is not offered when its roles are all in apps that are not enabled", async () => {
    const { dialog } = await rotate([grant("wiki", "reader")]);
    expect(await dialog.findByText(/Its roles are in apps that are not enabled/)).toBeTruthy();
    expect(dialog.queryByLabelText("Token request")).toBeNull();
  });
});
