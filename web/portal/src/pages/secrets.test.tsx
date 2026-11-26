// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderPortal, signedIn } from "../test/harness";

const agent = { id: "a1", name: "Robot", kind: "agent", client_id: "agent-a1", status: "active", version: 1, grants: [] };
const mapping = { id: "m1", group: "Engineering", app: "canvas", role: "editor" };

/** A click on the dialog element itself is a click on its backdrop. */
const clickBackdrop = (inside: HTMLElement) => fireEvent.click(inside.closest("dialog")!);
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

  it("keeps a new token on screen after a click outside", async () => {
    renderPortal("/t/t1/scim", routes);
    fireEvent.click(await screen.findByRole("button", { name: "New token" }));
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Okta" } });
    fireEvent.click(screen.getByRole("button", { name: "Create" }));
    clickBackdrop(await screen.findByDisplayValue("scim-token-1"));
    expect(screen.getByDisplayValue("scim-token-1")).toBeTruthy();
  });
});

describe("an invitation link", () => {
  it("stays on screen after a click outside", async () => {
    const inv = { id: "i1", email: "bo@acme.test", tenant_role: "member", app_roles: [], state: "pending", sent_count: 1, created_at: "2026-01-01T00:00:00Z", expires_at: "2026-01-08T00:00:00Z" };
    renderPortal("/t/t1/invitations", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/invitations": { body: { items: [inv] } },
      "POST /v1/tenants/t1/invitations/i1:resend": { body: { ...inv, accept_url: "https://x/accept?token=abc" } },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Resend" }));
    clickBackdrop(await screen.findByDisplayValue("https://x/accept?token=abc"));
    expect(screen.getByDisplayValue("https://x/accept?token=abc")).toBeTruthy();
  });
});
