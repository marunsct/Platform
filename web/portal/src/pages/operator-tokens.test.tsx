// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The operator tokens page: a token is shown once, and revoked after asking.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const token = (id: string, over: Record<string, unknown> = {}) => ({
  id, name: id, scopes: ["readiness:read"], created_by: "u1", created_at: "2026-12-01T00:00:00Z", expires_at: new Date(Date.now() + 9 * 86_400_000).toISOString(), last_used_at: null, revoked_at: null, ...over,
});
const routes = (items: () => unknown[], over: Routes = {}): Routes => ({
  ...signedIn(null, true),
  "GET /admin/v1/operator-tokens": () => ({ body: { items: items() } }),
  "GET /v1/apps": { body: { items: [{ id: "a1", slug: "notes", name: "Notes", status: "active", version: 1, manifest: { slug: "notes", name: "Notes" } }] } },
  ...over,
});

describe("operator tokens", () => {
  it("are made with the chosen scopes and end, and shown once", async () => {
    const list: unknown[] = [];
    let sent: { name: string; scopes: string[]; expires_at: string } | undefined;
    renderPortal("/operator/tokens", routes(() => list, {
      "POST /admin/v1/operator-tokens": (body) => {
        sent = body as typeof sent;
        list.push(token("ci", { scopes: sent!.scopes }));
        return { status: 201, body: token("ci", { scopes: sent!.scopes, secret: "mop_abc" }) };
      },
    }));
    fireEvent.click((await screen.findAllByRole("button", { name: "New token" }))[0]!);
    const dialog = within(await screen.findByRole("dialog", { name: "New operator token" }));
    const create = dialog.getByRole("button", { name: "Create token" });
    fireEvent.change(dialog.getByLabelText("Name"), { target: { value: " ci " } });
    expect(create).toHaveProperty("disabled", true); // a scope is needed
    fireEvent.click(dialog.getByLabelText("apps:write"));
    await dialog.findByRole("option", { name: "Notes" });
    fireEvent.change(dialog.getByLabelText("Conformance runs of an app"), { target: { value: "notes" } });
    fireEvent.change(dialog.getByLabelText("Works for"), { target: { value: "1" } });
    fireEvent.click(create);

    const once = await screen.findByRole("dialog", { name: "New operator token ci" });
    expect(within(once).getByLabelText("Token")).toHaveProperty("value", "mop_abc");
    expect(within(once).queryByRole("button", { name: "Close" })).toBeNull();
    expect(sent).toMatchObject({ name: "ci", scopes: ["apps:write", "app-conformance:notes"] });
    expect(Math.abs(Date.parse(sent!.expires_at) - Date.now() - 86_400_000)).toBeLessThan(60_000);
    fireEvent.click(within(once).getByRole("button", { name: "I have copied it" }));
    expect(screen.queryByDisplayValue("mop_abc")).toBeNull();
    const row = await screen.findByRole("row", { name: /ci/ });
    expect(row.textContent).toContain("apps:write");
  });

  it("are revoked after a question that names the token", async () => {
    let revoked_at: string | null = null;
    const { calls } = renderPortal("/operator/tokens", routes(() => [token("ci", { revoked_at }), token("old", { expires_at: "2026-01-01T00:00:00Z" })], {
      "DELETE /admin/v1/operator-tokens/ci": () => {
        revoked_at = "2026-12-24T00:00:00Z";
        return { status: 204 };
      },
    }));
    const row = await screen.findByRole("row", { name: /ci/ });
    expect(screen.queryByRole("row", { name: /old/ })).toBeNull(); // no longer works: shown when asked for
    fireEvent.click(within(row).getByRole("button", { name: "Revoke ci" }));
    const ask = await screen.findByRole("dialog", { name: "Revoke ci?" });
    expect(calls.some((c) => c.startsWith("DELETE"))).toBe(false);
    fireEvent.click(within(ask).getByRole("button", { name: "Revoke" }));
    await screen.findByText("ci revoked");
    fireEvent.click(await screen.findByRole("button", { name: "Show 2 that no longer work" }));
    expect((await screen.findByRole("row", { name: /old/ })).textContent).toContain("expired");
    expect(screen.getByRole("row", { name: /ci/ }).textContent).toContain("revoked");
    expect(screen.queryByRole("button", { name: /^Revoke/ })).toBeNull();
  });

  it("say why one was not made, and keep the form", async () => {
    renderPortal("/operator/tokens", routes(() => [], { "POST /admin/v1/operator-tokens": problem(422, "invalid", "the installation holds 100 live operator tokens; revoke one first") }));
    fireEvent.click((await screen.findAllByRole("button", { name: "New token" }))[0]!);
    const dialog = within(await screen.findByRole("dialog", { name: "New operator token" }));
    fireEvent.change(dialog.getByLabelText("Name"), { target: { value: "ci" } });
    fireEvent.click(dialog.getByLabelText("audit:read"));
    fireEvent.click(dialog.getByRole("button", { name: "Create token" }));
    await waitFor(() => expect(dialog.getByRole("alert").textContent).toContain("revoke one first"));
    expect(dialog.getByLabelText("Name")).toHaveProperty("value", "ci");
  });

  it("are no page of anyone else", async () => {
    const { calls } = renderPortal("/operator/tokens", signedIn("owner"));
    await screen.findByText(/no such page|not found/i);
    expect(calls.some((c) => c.includes("operator-tokens"))).toBe(false);
  });
});
