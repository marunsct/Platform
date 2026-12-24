// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderPortal, signedIn } from "../test/harness";

const event = { id: 7, seq: 7, time: "2026-01-01T00:00:00Z", actor: { kind: "user", email: "ann@acme.test" }, action: "membership.added", target: "user:u2", hash: "abc123", data: {} };

describe("an audit event", () => {
  it("opens and closes from a button that says whether it is open", async () => {
    renderPortal("/t/t1/audit", { ...signedIn("owner"), "GET /v1/tenants/t1/audit": { body: { items: [event] } } });
    const button = await screen.findByRole("button", { name: /membership\.added/ });
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText(/abc123/)).toBeNull();

    fireEvent.click(button); // what Enter and Space do on a button
    expect(button.getAttribute("aria-expanded")).toBe("true");
    const details = screen.getByText(/abc123/);
    expect(document.getElementById(button.getAttribute("aria-controls")!)?.contains(details)).toBe(true);

    fireEvent.click(button);
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText(/abc123/)).toBeNull();
  });

  it("still opens with a click on the row", async () => {
    renderPortal("/t/t1/audit", { ...signedIn("owner"), "GET /v1/tenants/t1/audit": { body: { items: [event] } } });
    fireEvent.click(await screen.findByText("user:u2"));
    expect(screen.getByText(/abc123/)).toBeTruthy();
  });

  it("leaves this organisation's own address out of the target, which an open event shows whole", async () => {
    const target = "tenants/t1/grants/g9";
    renderPortal("/t/t1/audit", { ...signedIn("owner"), "GET /v1/tenants/t1/audit": { body: { items: [{ ...event, target }] } } });
    fireEvent.click(await screen.findByText("grants/g9"));
    expect(screen.getByText(target)).toBeTruthy();
  });
});
