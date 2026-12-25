// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Connected programs: a person's own on My account, an organisation's on Agents, and the switch in the security policy.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderPortal, signedIn } from "../test/harness";

const row = {
  id: "c1", tenant_id: "t1", tenant_name: "Acme", client_id: "https://claude.ai/oauth/client.json", client_name: "Claude", client_host: "claude.ai", user_id: "u2", user_name: "Bob",
  app: "notes", app_name: "Notes", permissions: ["note.read"], granted_at: "2026-01-01T00:00:00Z", expires_at: "2999-01-01T00:00:00Z", last_used_at: null, withdrawn_at: null,
};

describe("connected programs", () => {
  for (const [path, at, who] of [["/account", "/v1/me/client-consents", "Acme"], ["/t/t1/agents", "/v1/tenants/t1/client-consents", "Bob"]] as const) {
    it(`are listed with where they come from, and ended after a question (${path})`, async () => {
      const { calls } = renderPortal(path, {
        ...signedIn("owner"),
        "GET /v1/tenants/t1/agents": { body: { items: [] } },
        [`GET ${at}`]: { body: { items: [row] } },
        [`DELETE ${at}/c1`]: { status: 204 },
      });
      const line = await screen.findByRole("row", { name: /Claude/ });
      for (const text of ["from claude.ai", who, "Notes", "note.read", "never"]) expect(within(line).getByText(text)).toBeTruthy();
      fireEvent.click(within(line).getByRole("button", { name: /Disconnect/ }));
      expect(calls.some((c) => c.startsWith("DELETE"))).toBe(false);
      fireEvent.click(within(screen.getByText("Disconnect Claude?").closest("dialog")!).getByRole("button", { name: "Disconnect" }));
      await waitFor(() => expect(calls).toContain(`DELETE ${at}/c1`));
    });
  }

  it("take no room when there are none", async () => {
    const { calls } = renderPortal("/account", { ...signedIn("member"), "GET /v1/me/client-consents": { body: { items: [] } } });
    await waitFor(() => expect(calls).toContain("GET /v1/me/client-consents"));
    expect(screen.queryByText("Connected programs")).toBeNull();
  });
});

describe("the security policy on outside programs", () => {
  const policy = { tenant_id: "t1", require_mfa: false, session_max_age: null, idle_timeout: null, allowed_email_domains: [], ip_allowlist: [], outside_clients: "off", version: 3, updated_at: null };
  const page = (role: "owner" | "admin", over: object = {}) => {
    const sent: object[] = [];
    renderPortal("/t/t1/settings", {
      ...signedIn(role),
      "GET /v1/tenants/t1/security-policy": { body: { ...policy, ...over } },
      "PUT /v1/tenants/t1/security-policy": (body) => {
        sent.push(body as object);
        return { body: { ...policy, ...(body as object), version: 4 } };
      },
    });
    return sent;
  };

  it("an owner allows them", async () => {
    const sent = page("owner");
    fireEvent.change(await screen.findByLabelText("Outside programs"), { target: { value: "on" } });
    fireEvent.click(screen.getByRole("button", { name: "Save security policy" }));
    await waitFor(() => expect(sent).toMatchObject([{ outside_clients: "on" }]));
  });

  it("an admin does not, but may turn them off", async () => {
    page("admin");
    expect(((await screen.findByLabelText("Outside programs")) as HTMLSelectElement).disabled).toBe(true);
  });

  it("a server that does not know them is not sent them", async () => {
    const sent = page("owner", { outside_clients: undefined });
    await screen.findByLabelText("IP allow-list");
    expect(screen.queryByLabelText("Outside programs")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Save security policy" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(Object.keys(sent[0]!)).not.toContain("outside_clients");
  });
});
