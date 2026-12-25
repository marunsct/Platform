// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// API keys: a person's own on My account, a service account's on Agents, and what the security policy says of them.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const KEY = "mk_" + "s".repeat(43);
const row = {
  id: "k1", tenant_id: "t1", tenant_name: "Acme", holder_id: "u1", holder_kind: "human", holder_name: "Ann", holder_email: null, app: "notes", app_name: "Notes",
  name: "nightly export", prefix: "mk_ssssssss", permissions: ["note.read"], created_by: "u1", created_at: "2026-01-01T00:00:00Z", expires_at: "2999-01-01T00:00:00Z", last_used_at: null,
};
const options = { allowed: true, max_days: 365, apps: [
  { app: "canvas", name: "Canvas", permissions: [{ name: "run.start" }] },
  { app: "notes", name: "Notes", permissions: [{ name: "note.read", description: "Read notes" }, { name: "note.write" }] },
] };
const mine = (over: Routes = {}): Routes => ({
  ...signedIn("member"),
  "GET /v1/me/api-keys": { body: { items: [row] } },
  "GET /v1/tenants/t1/api-key-options": { body: options },
  ...over,
});
const open = async () => {
  fireEvent.click(await screen.findByRole("button", { name: "New key" }));
  return (await screen.findByText("New API key")).closest("dialog")!;
};
const change = (el: HTMLElement, value: string) => fireEvent.change(el, { target: { value } });

describe("my API keys", () => {
  it("are listed, and one is revoked after a question", async () => {
    const { calls } = renderPortal("/account", mine({ "DELETE /v1/me/api-keys/k1": { status: 204 } }));
    const at = await screen.findByRole("row", { name: /nightly export/ });
    for (const text of ["Notes", "Acme", "mk_ssssssss…", "never", "note.read"]) expect(within(at).getByText(text)).toBeTruthy();
    fireEvent.click(within(at).getByRole("button", { name: /Revoke/ }));
    expect(calls).not.toContain("DELETE /v1/me/api-keys/k1");
    fireEvent.click(screen.getByRole("button", { name: "Revoke key" }));
    await waitFor(() => expect(calls).toContain("DELETE /v1/me/api-keys/k1"));
  });

  it("a new one has nothing ticked at first, is shown once and is kept nowhere", async () => {
    let sent: unknown;
    const { qc } = renderPortal("/account", mine({
      "POST /v1/me/api-keys": (body) => {
        sent = body;
        return { status: 201, body: { ...row, key: KEY } };
      },
    }));
    const form = within(await open());
    change(await form.findByLabelText("App"), "notes");
    expect(form.getAllByRole("checkbox").map((c) => (c as HTMLInputElement).checked)).toEqual([false, false]);
    expect((form.getByLabelText("Expires in") as HTMLSelectElement).value).toBe("90");
    change(form.getByLabelText("Name"), "nightly export");
    fireEvent.click(form.getByRole("button", { name: "Make key" }));
    expect(await form.findByText("Tick at least one thing it may do.")).toBeTruthy();
    expect(sent).toBeUndefined();
    fireEvent.click(form.getByLabelText(/note\.read/));
    fireEvent.click(form.getByRole("button", { name: "Make key" }));

    const shown = await screen.findByDisplayValue(KEY);
    expect(sent).toEqual({ tenant_id: "t1", app: "notes", name: "nightly export", permissions: ["note.read"], expires_in_days: 90 });
    expect(screen.getByText(/Authorization: Bearer/)).toBeTruthy();
    const kept = () => JSON.stringify([...qc.getQueryCache().getAll(), ...qc.getMutationCache().getAll()].map((x) => x.state));
    expect(kept()).not.toContain(KEY);
    fireEvent(shown.closest("dialog")!, new Event("cancel", { cancelable: true }));
    expect(screen.getByDisplayValue(KEY)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "I have copied it" }));
    await waitFor(() => expect(document.body.innerHTML).not.toContain(KEY));
    expect(kept()).not.toContain(KEY);
  });

  it("what was ticked for one app is not kept for another", async () => {
    renderPortal("/account", mine());
    const form = within(await open());
    fireEvent.click(await form.findByLabelText(/run\.start/));
    change(form.getByLabelText("App"), "notes");
    change(form.getByLabelText("App"), "canvas");
    expect((form.getByLabelText(/run\.start/) as HTMLInputElement).checked).toBe(false);
  });

  it("are not offered where the organisation forbids them", async () => {
    renderPortal("/account", mine({ "GET /v1/tenants/t1/api-key-options": { body: { ...options, allowed: false } } }));
    const form = within(await open());
    expect(await form.findByText("Acme does not allow API keys.")).toBeTruthy();
    expect(form.queryByLabelText("Name")).toBeNull();
    expect((form.getByRole("button", { name: "Make key" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("live no longer than the organisation allows", async () => {
    renderPortal("/account", mine({ "GET /v1/tenants/t1/api-key-options": { body: { ...options, max_days: 45 } } }));
    const life = within(await open());
    const select = (await life.findByLabelText("Expires in")) as HTMLSelectElement;
    expect([...select.options].map((o) => o.value)).toEqual(["30", "45"]);
    expect(select.value).toBe("45");
  });

  it("lead to the second factor when the organisation wants one", async () => {
    let asked = 0;
    renderPortal("/account", mine({ "POST /v1/me/api-keys": problem(401, "insufficient-user-authentication", "This organisation requires a second factor.") }), { stepUp: () => void asked++ });
    const form = within(await open());
    change(await form.findByLabelText("Name"), "x");
    fireEvent.click(form.getByLabelText(/run\.start/));
    fireEvent.click(form.getByRole("button", { name: "Make key" }));
    fireEvent.click(await form.findByRole("button", { name: "Continue with your second factor" }));
    expect(asked).toBe(1);
  });
});

describe("a service account's API keys", () => {
  const agent = (kind: string) => ({ id: "a1", name: "Report bot", kind, client_id: "svc-a1", status: "active", version: 1, grants: [] });
  it("are made for it, and an AI agent has none", async () => {
    let sent: unknown;
    const { calls } = renderPortal("/t/t1/agents", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/agents": { body: { items: [agent("service")] } },
      "GET /v1/tenants/t1/api-keys": { body: { items: [] } },
      "GET /v1/tenants/t1/api-key-options": { body: options },
      "POST /v1/tenants/t1/agents/a1/api-keys": (body) => {
        sent = body;
        return { status: 201, body: { ...row, key: KEY } };
      },
    });
    fireEvent.click(await screen.findByRole("button", { name: "API keys" }));
    fireEvent.click(await screen.findByRole("button", { name: "New key" }));
    const form = within((await screen.findByText("New API key for Report bot")).closest("dialog")!);
    expect(form.queryByLabelText("Organisation")).toBeNull();
    change(await form.findByLabelText("Name"), "ci");
    fireEvent.click(form.getByLabelText(/run\.start/));
    change(form.getByLabelText("Expires in"), "365");
    fireEvent.click(form.getByRole("button", { name: "Make key" }));
    await screen.findByDisplayValue(KEY);
    expect(sent).toEqual({ app: "canvas", name: "ci", permissions: ["run.start"], expires_in_days: 365 });
    expect(calls.filter((c) => c.includes("/me/api-keys"))).toEqual([]);
  });

  it("is no action of an AI agent", async () => {
    renderPortal("/t/t1/agents", { ...signedIn("owner"), "GET /v1/tenants/t1/agents": { body: { items: [agent("agent")] } } });
    await screen.findByRole("button", { name: "Rotate" });
    expect(screen.queryByRole("button", { name: "API keys" })).toBeNull();
  });
});

describe("the security policy on API keys", () => {
  const policy = { tenant_id: "t1", require_mfa: false, session_max_age: null, idle_timeout: null, allowed_email_domains: [], ip_allowlist: [], api_keys: "on", api_key_max_days: null, version: 3, updated_at: null };
  const page = (role: "owner" | "admin", over: object = {}) => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/settings", {
      ...signedIn(role),
      "GET /v1/tenants/t1/security-policy": { body: { ...policy, ...over } },
      "PUT /v1/tenants/t1/security-policy": (body) => {
        sent.push(body);
        return { body: { ...policy, ...(body as object), version: 4 } };
      },
    });
    return sent;
  };
  const save = () => fireEvent.click(screen.getByRole("button", { name: "Save security policy" }));

  it("turns them off and shortens their life", async () => {
    const sent = page("admin");
    change(await screen.findByLabelText("API keys"), "off");
    change(screen.getByLabelText("Longest life of a key, in days"), "400");
    save();
    expect(await screen.findByText(/1 to 365 days/)).toBeTruthy();
    expect(sent).toEqual([]);
    change(screen.getByLabelText("Longest life of a key, in days"), "30");
    save();
    await waitFor(() => expect(sent).toMatchObject([{ api_keys: "off", api_key_max_days: 30 }]));
  });

  it("only owners allow them again", async () => {
    page("admin", { api_keys: "off" });
    expect(((await screen.findByLabelText("API keys")) as HTMLSelectElement).disabled).toBe(true);
  });

  it("a server that does not know them is not sent them", async () => {
    const sent = page("owner", { api_keys: undefined, api_key_max_days: undefined });
    await screen.findByLabelText("IP allow-list");
    expect(screen.queryByLabelText("API keys")).toBeNull();
    save();
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(Object.keys(sent[0] as object)).not.toContain("api_keys");
  });
});
