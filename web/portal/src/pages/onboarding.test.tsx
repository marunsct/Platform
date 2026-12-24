// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { cleanup, fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn } from "../test/harness";

const inv = { id: "i1", email: "bo@else.test", tenant_role: "member", app_roles: [], state: "pending", sent_count: 1, created_at: "2026-01-01T00:00:00Z", expires_at: "2026-01-08T00:00:00Z" };
const invitations = { ...signedIn("admin"), "GET /v1/tenants/t1/invitations": { body: { items: [inv] } } };
const reason = "temporary passwords need a verified domain";

describe("onboarding", () => {
  it.each(["/t/t1/members", "/t/t1/invitations"])("%s tells admins that people join by invitation", async (path) => {
    renderPortal(path, { ...invitations, "GET /v1/tenants/t1/members": { body: { items: [] } }, "GET /v1/tenants/t1/grants": { body: { items: [] } } });
    await screen.findByText(/they join when they accept/);
    expect(screen.getByRole("link", { name: "domain this organisation has verified" })).toBeTruthy();
  });

  it("shows the server's reason for a refusal and points to a normal invitation", async () => {
    renderPortal("/t/t1/invitations", { ...invitations, "POST /v1/tenants/t1/invitations/i1:resend": problem(403, "domain-not-verified", reason) });
    fireEvent.click(await screen.findByRole("button", { name: "Resend" }));
    await screen.findByText("Temporary passwords need a verified domain. Use Invite people to send them a normal invitation instead.");
  });

  it("shows a specific reason from a plain forbidden answer in the invite dialog", async () => {
    renderPortal("/t/t1/invitations?invite=true", { ...invitations, "POST /v1/tenants/t1/invitations": problem(403, "forbidden", "only owners invite owners") });
    fireEvent.change(await screen.findByLabelText("Email"), { target: { value: "cy@else.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Send invitation" }));
    await screen.findByText("Only owners invite owners.");
  });

  it("keeps 'need admin' wording for a role refusal, without the invitation hint", async () => {
    renderPortal("/t/t1/invitations", { ...invitations, "POST /v1/tenants/t1/invitations/i1:resend": problem(403, "forbidden", "you do not have permission to do this") });
    fireEvent.click(await screen.findByRole("button", { name: "Resend" }));
    await screen.findByText("You need admin access for this.");
  });
});

describe("creating an organisation", () => {
  const me = (tenant_signup: string, operator = false) => ({ "GET /v1/me": { body: { user: { id: "u1", email: "ann@acme.test", display_name: "Ann" }, operator, tenant_signup } } });

  it("is offered in the switcher to someone who has one already, when sign-up is open", async () => {
    let sent: unknown;
    renderPortal("/account", {
      ...signedIn("owner"),
      ...me("open"),
      "POST /v1/tenants": (body) => {
        sent = body;
        return { status: 201, body: { id: "t2", slug: "second", name: "Second" } };
      },
    });
    fireEvent.click(await screen.findByRole("button", { name: /Acme/ }));
    fireEvent.click(screen.getByRole("button", { name: "Create organisation" }));
    fireEvent.change(await screen.findByLabelText("Name"), { target: { value: "Second" } });
    fireEvent.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(sent).toEqual({ name: "Second", slug: "second" }));
  });

  const dialog = async (reply = problem(409, "conflict", "conflict: tenant_slug_key")) => {
    const sent: unknown[] = [];
    renderPortal("/", { ...signedIn(null), ...me("open"), "POST /v1/tenants": (body) => (sent.push(body), reply) });
    fireEvent.click(await screen.findByRole("button", { name: "Create an organisation" }));
    const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } });
    await screen.findByLabelText("Name");
    return { sent, type, slug: () => (screen.getByLabelText("Address name") as HTMLInputElement).value, create: () => screen.getByRole("button", { name: "Create" }) };
  };

  it("suggests an address name until one is typed, and takes only a valid one", async () => {
    const d = await dialog();
    d.type("Name", "AI");
    expect(d.slug()).toBe("ai");
    expect(d.create()).toHaveProperty("disabled", true);
    d.type("Name", "株式会社");
    expect(d.slug()).toBe("");
    expect(d.create()).toHaveProperty("disabled", true);
    d.type("Address name", "kaisha");
    d.type("Name", "株式会社 Tokyo");
    expect(d.slug()).toBe("kaisha");
    expect(d.create()).toHaveProperty("disabled", false);
  });

  it.each([
    ["taken", problem(409, "conflict", "conflict: tenant_slug_key"), /address name is taken/],
    ["reserved", problem(422, "invalid", 'slug "admin" must be 3-40 lower-case letters, digits or inner hyphens, and not reserved'), /reserved for the product/],
  ])("says under the address name that it is %s, and leaves it to be changed", async (_, reply, said) => {
    const d = await dialog(reply);
    d.type("Name", "Admin");
    fireEvent.click(d.create());
    const alert = await screen.findByText(said);
    expect(screen.getByLabelText("Address name").getAttribute("aria-describedby")).toContain(alert.closest("[id]")!.id);
    d.type("Address name", "admin-team");
    expect(screen.queryByText(said)).toBeNull();
    fireEvent.click(d.create());
    await waitFor(() => expect(d.sent).toHaveLength(2));
    expect(d.sent[1]).toEqual({ name: "Admin", slug: "admin-team" });
  });

  it("is not offered when only operators create them", async () => {
    renderPortal("/account", { ...signedIn("owner", true), ...me("operators", true) });
    fireEvent.click(await screen.findByRole("button", { name: /Acme/ }));
    screen.getByRole("button", { name: "Installation" });
    expect(screen.queryByRole("button", { name: "Create organisation" })).toBeNull();
  });

  it("is offered to a person with none only when sign-up is open", async () => {
    renderPortal("/", { ...signedIn(null), ...me("open") });
    await screen.findByRole("button", { name: "Create an organisation" });
    cleanup();
    renderPortal("/", { ...signedIn(null), ...me("operators") });
    await screen.findByText("You are not in any organisation yet");
    expect(screen.queryByRole("button", { name: "Create an organisation" })).toBeNull();
  });
});
