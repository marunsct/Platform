// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn } from "../test/harness";

const agent = { id: "a1", name: "Robot", kind: "agent", client_id: "agent-a1", status: "active", version: 1, grants: [] };
const mapping = { id: "m1", group: "Engineering", app: "canvas", role: "editor" };

/** A click on the dialog element itself is a click on its backdrop. */
const clickBackdrop = (inside: HTMLElement) => fireEvent.click(inside.closest("dialog")!);
/** Escape, as a browser tells a dialog of it. */
const escape = (inside: HTMLElement) => fireEvent(inside.closest("dialog")!, new Event("cancel", { cancelable: true }));
const posts = (calls: string[]) => calls.filter((c) => !c.startsWith("GET"));

describe("rotating an agent secret", () => {
  const routes = {
    ...signedIn("owner"),
    "GET /v1/tenants/t1/agents": { body: { items: [agent] } },
    "POST /v1/tenants/t1/agents/a1:rotate-secret": { body: { ...agent, client_secret: "s3cret" } },
  };

  it("asks first, then shows a secret that a click outside does not close", async () => {
    const { calls } = renderPortal("/t/t1/agents", routes);
    fireEvent.click(await screen.findByRole("button", { name: "Rotate" }));
    expect(screen.getByText("Rotate the secret of Robot?")).toBeTruthy();
    expect(posts(calls)).toEqual([]);

    fireEvent.click(screen.getByRole("button", { name: "Rotate secret" }));
    const secret = await screen.findByDisplayValue("s3cret");
    clickBackdrop(secret);
    escape(secret);
    expect(within(secret.closest("dialog")!).queryByRole("button", { name: "Close" })).toBeNull();
    expect(screen.getByDisplayValue("s3cret")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByDisplayValue("s3cret")).toBeNull());
  });

  it("does nothing when cancelled", async () => {
    const { calls } = renderPortal("/t/t1/agents", routes);
    fireEvent.click(await screen.findByRole("button", { name: "Rotate" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByText("Rotate the secret of Robot?")).toBeNull();
    expect(posts(calls)).toEqual([]);
  });

  it("still closes an ordinary dialog on a click outside", async () => {
    renderPortal("/t/t1/agents", routes);
    fireEvent.click(await screen.findByRole("button", { name: "Rotate" }));
    clickBackdrop(screen.getByText("Rotate the secret of Robot?"));
    expect(screen.queryByText("Rotate the secret of Robot?")).toBeNull();
  });
});

describe("the credentials of an agent", () => {
  const holds = { ...agent, grants: [{ id: "g1", tenant_id: "t1", app_id: "x", app: "canvas", workspace_id: null, subject_type: "user", subject_id: "a1", role: "runner", status: "active", version: 1 }] };
  const made = { ...holds, client_secret: "s3cret", token_endpoint: "https://id.test/token" };
  const routes = {
    ...signedIn("owner"),
    "GET /v1/apps": { body: { items: [] } },
    "GET /v1/tenants/t1/apps": { body: { items: [{ tenant_id: "t1", app_id: "x", app: "canvas", status: "enabled", version: 1 }] } },
    "GET /v1/apps/canvas/roles": { body: { items: [] } },
    "GET /v1/tenants/t1/agents": { body: { items: [holds] } },
    "POST /v1/tenants/t1/agents": { status: 201, body: made },
    "POST /v1/tenants/t1/agents/a1:rotate-secret": { body: made },
  };
  const start = {
    rotated: async () => {
      fireEvent.click(await screen.findByRole("button", { name: "Rotate" }));
      fireEvent.click(screen.getByRole("button", { name: "Rotate secret" }));
    },
    created: async () => {
      fireEvent.click(await screen.findByRole("button", { name: "New agent" }));
      fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Robot" } });
      fireEvent.click(screen.getByRole("button", { name: "Create" }));
    },
  };

  it.each(["created", "rotated"] as const)("are in the open dialog alone when it was %s, and gone once it is closed", async (how) => {
    const { qc, calls } = renderPortal("/t/t1/agents", routes);
    // what the portal keeps of the server's answers
    const kept = () => JSON.stringify([...qc.getQueryCache().getAll(), ...qc.getMutationCache().getAll()].map((x) => x.state));
    await start[how]();
    const block = await screen.findByLabelText("Token request");
    expect(screen.getAllByText(/s3cret/)).toEqual([block]); // beside the field that holds it
    expect(kept()).not.toContain("s3cret");
    const before = posts(calls).length;
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByLabelText("Token request")).toBeNull());
    expect(document.body.innerHTML).not.toContain("s3cret");
    expect(screen.queryByDisplayValue("s3cret")).toBeNull();
    expect(kept()).not.toContain("s3cret");
    expect(posts(calls)).toHaveLength(before); // nothing was sent with it
  });
});

describe("directory sync", () => {
  const routes = {
    ...signedIn("owner"),
    "GET /v1/tenants/t1/scim/tokens": { body: { scim_base_url: "https://x/scim", items: [] } },
    "GET /v1/tenants/t1/scim/group-mappings": { body: { items: [mapping] } },
    "GET /v1/tenants/t1/apps": { body: { items: [] } },
    "DELETE /v1/tenants/t1/scim/group-mappings/m1": { status: 204 },
    "POST /v1/tenants/t1/scim/tokens": { status: 201, body: { id: "k1", name: "Okta", token: "scim-token-1" } },
  };

  it("asks before removing a group mapping", async () => {
    const { calls } = renderPortal("/t/t1/scim", routes);
    fireEvent.click(await screen.findByRole("button", { name: "Remove" }));
    expect(screen.getByText("Remove this mapping?")).toBeTruthy();
    expect(posts(calls)).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Remove mapping" }));
    await waitFor(() => expect(posts(calls)).toEqual(["DELETE /v1/tenants/t1/scim/group-mappings/m1"]));
  });

  it("keeps a new token on screen after a click outside and Escape", async () => {
    renderPortal("/t/t1/scim", routes);
    fireEvent.click(await screen.findByRole("button", { name: "New token" }));
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Okta" } });
    fireEvent.click(screen.getByRole("button", { name: "Create" }));
    const token = await screen.findByDisplayValue("scim-token-1");
    clickBackdrop(token);
    escape(token);
    expect(screen.getByDisplayValue("scim-token-1")).toBeTruthy();
  });
});

describe("an invitation link", () => {
  it("stays on screen after a click outside and Escape", async () => {
    const inv = { id: "i1", email: "bo@acme.test", tenant_role: "member", app_roles: [], state: "pending", sent_count: 1, created_at: "2026-01-01T00:00:00Z", expires_at: "2026-01-08T00:00:00Z" };
    renderPortal("/t/t1/invitations", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/invitations": { body: { items: [inv] } },
      "POST /v1/tenants/t1/invitations/i1:resend": { body: { ...inv, accept_url: "https://x/accept?token=abc" } },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Resend" }));
    const link = await screen.findByDisplayValue("https://x/accept?token=abc");
    clickBackdrop(link);
    escape(link);
    expect(screen.getByDisplayValue("https://x/accept?token=abc")).toBeTruthy();
  });
});

describe("the signing secret of a streaming destination", () => {
  it("stays on screen after a click outside and Escape", async () => {
    const sink = { id: "s1", url: "https://siem.acme.test/in", status: "active", cursor: 0, delivered: 0, attempts: 0, created_at: "2026-01-01T00:00:00Z" };
    renderPortal("/t/t1/audit?view=destinations", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/audit": { body: { items: [] } },
      "GET /v1/tenants/t1/audit/sinks": { body: { items: [] } },
      "POST /v1/tenants/t1/audit/sinks": { status: 201, body: { ...sink, secret: "whsec_1" } },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Add destination" }));
    fireEvent.change(screen.getByLabelText("URL"), { target: { value: sink.url } });
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    const secret = await screen.findByDisplayValue("whsec_1");
    clickBackdrop(secret);
    escape(secret);
    expect(screen.getByDisplayValue("whsec_1")).toBeTruthy();
  });
});

describe("a refused deletion", () => {
  it("says why in its dialog, and no longer when it is asked again", async () => {
    renderPortal("/t/t1/agents", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/agents": { body: { items: [agent] } },
      "DELETE /v1/tenants/t1/agents/a1": problem(409, "conflict", "Robot is used by a sync."),
    });
    fireEvent.click(await screen.findByRole("button", { name: "More actions for Robot" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Delete" }));
    const dialog = within(screen.getByText("Delete Robot?").closest("dialog")!);
    fireEvent.click(dialog.getByRole("button", { name: "Delete" }));
    expect((await dialog.findByRole("alert")).textContent).toContain("Robot is used by a sync.");
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    fireEvent.click(dialog.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "More actions for Robot" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Delete" }));
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
