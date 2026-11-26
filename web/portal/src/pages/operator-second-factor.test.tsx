// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

/** An operator whose sign-in shows no second factor, a member of "t1" with the given role. */
function waiting(role: "owner" | null): Routes {
  return {
    ...signedIn(role),
    "GET /v1/me": { body: { user: { id: "u1", email: "ann@acme.test", display_name: "Ann" }, operator: false, operator_second_factor_required: true } },
  };
}

describe("an operator without a second factor", () => {
  it("is led to give one instead of the operator pages", async () => {
    const { calls, auth } = renderPortal("/operator/tenants", waiting("owner"));
    await screen.findByText("Second factor needed", { selector: "h1" });
    expect(auth.stepUp).not.toHaveBeenCalled(); // only when asked: never round in circles
    fireEvent.click(screen.getByRole("button", { name: "Continue with your second factor" }));
    expect(auth.stepUp).toHaveBeenCalledOnce();
    expect(calls.some((c) => c.includes("/admin/v1/"))).toBe(false);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("is told when signing in again did not help", async () => {
    renderPortal("/operator", waiting(null), { steppedUp: () => true });
    expect((await screen.findByRole("alert")).textContent).toContain("still sees no second factor");
  });

  it("finds Installation in the switcher", async () => {
    renderPortal("/account", waiting("owner"));
    fireEvent.click(await screen.findByRole("button", { name: /Acme/ }));
    fireEvent.click(screen.getByRole("button", { name: "Installation" }));
    await screen.findByRole("button", { name: "Continue with your second factor" });
  });

  it("is asked for it on another organisation's page", async () => {
    renderPortal("/t/other/members", waiting("owner"));
    await screen.findByRole("button", { name: "Continue with your second factor" });
    expect(screen.queryByText("Not a member of this organisation")).toBeNull();
  });

  it("uses their own organisation as anyone does", async () => {
    renderPortal("/t/t1/members", { ...waiting("owner"), "GET /v1/tenants/t1/members": { body: { items: [] } } });
    await screen.findByRole("heading", { level: 1, name: "Members" });
    expect(screen.queryByRole("button", { name: "Continue with your second factor" })).toBeNull();
  });

  it("is offered it when a request is refused for the lack of it", async () => {
    const stepUp = vi.fn();
    // the sign-in the portal knows of had one; the server has since stopped accepting it
    renderPortal("/operator", {
      ...signedIn(null, true),
      "GET /admin/v1/stats": problem(403, "operator-second-factor-required", "operator access needs a second factor"),
    }, { stepUp });
    fireEvent.click(await screen.findByRole("button", { name: "Continue with your second factor" }));
    expect(stepUp).toHaveBeenCalledOnce();
  });
});
