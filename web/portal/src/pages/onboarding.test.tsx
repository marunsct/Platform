// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen } from "@testing-library/react";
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
