// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn } from "../test/harness";

describe("an operator who is not a member", () => {
  it("is told that admin views need support access", async () => {
    renderPortal("/t/t1/agents", {
      ...signedIn(null, true),
      "GET /v1/tenants/t1/agents": problem(403, "support-access-required", "operators see a tenant's admin views only with support access the tenant approved"),
    });
    await screen.findByText("Support access needed");
    expect(screen.getByRole("note").textContent).toContain("not a member");
    expect(screen.queryByText("You need admin access")).toBeNull();
    expect(screen.queryByRole("button", { name: "New agent" })).toBeNull();
  });

  it("gets no controls that would be refused, but can rename the organisation", async () => {
    renderPortal("/t/t1/sso", { ...signedIn(null, true), "GET /v1/tenants/t1/domains": { body: { items: [] } } });
    await screen.findByText("No domains yet");
    expect(screen.queryByRole("button", { name: "Add domain" })).toBeNull();
    screen.getByRole("link", { name: "Overview" }).click();
    await screen.findByRole("button", { name: "Rename" });
  });

  it("who is a member acts as that member", async () => {
    renderPortal("/t/t1/agents", signedIn("member", true));
    await screen.findByText("You need admin access");
    expect(screen.queryByRole("note")).toBeNull();
  });
});

describe("a rejected sign-in", () => {
  it("is shown with a way to sign out, whatever the page", async () => {
    const { auth } = renderPortal("/t/t1/agents", { "GET /v1/me": problem(401, "unauthenticated", "audience not accepted") }, { reauthenticate: () => false });
    await screen.findByText(/audience not accepted/);
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    expect(auth.signOut).toHaveBeenCalled();
  });
});

describe("audit filters", () => {
  it("fetch when typing pauses, not at each keystroke", async () => {
    const { calls } = renderPortal("/t/t1/audit", { ...signedIn("owner"), "GET /v1/tenants/t1/audit": { body: { items: [] } } });
    await screen.findByText("No events match");
    const box = screen.getByLabelText("Filter by action");
    for (const value of ["m", "me", "mem"]) fireEvent.change(box, { target: { value } });
    const audit = () => calls.filter((c) => c.includes("/audit?"));
    expect(audit()).toHaveLength(1);
    await waitFor(() => expect(audit()).toHaveLength(2));
    expect(audit()[1]).toContain("action=mem");
  });
});
