// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The installation's audit log in the operator area.
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderPortal, signedIn } from "../test/harness";

const event = { id: 9, seq: 4, tenant_id: null, time: "2026-01-01T00:00:00Z", actor: { kind: "operator", email: "op@host.test" }, action: "operator.tenant.status.changed", target: "tenants/t9", hash: "abc", data: { action: "suspend", status: "suspended" } };
const names = { tenants: { t9: "Acme" } };

describe("the installation's audit log", () => {
  it("lists the installation chain only, filters it and verifies it", async () => {
    const { calls } = renderPortal("/operator/audit", {
      ...signedIn(null, true),
      "GET /admin/v1/audit": { body: { items: [event], names, next_cursor: null } },
      "GET /admin/v1/audit:verify": { body: { ok: true, events: 4, head_seq: 4 } },
    });
    await screen.findByRole("button", { name: "op@host.test (operator) changed the status of Acme to suspended." });
    fireEvent.change(screen.getByLabelText("What"), { target: { value: "operator,installation." } });
    await waitFor(() => expect(calls).toContain("GET /admin/v1/audit?tenant=installation&limit=50&include=names&action=operator%2Cinstallation."));
    expect(calls.filter((c) => c.startsWith("GET /admin/v1/audit?")).every((c) => c.includes("tenant=installation"))).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Verify chain" }));
    await screen.findByText("4 events checked, no tampering found.");
    expect(calls).toContain("GET /admin/v1/audit:verify?full=true");
  });

  it("does not call an unfinished check a broken chain", async () => {
    renderPortal("/operator/audit", {
      ...signedIn(null, true),
      "GET /admin/v1/audit": { body: { items: [event], names, next_cursor: null } },
      "GET /admin/v1/audit:verify": { status: 202, body: { ok: false, complete: false, events: 2, verified_seq: 2, head_seq: 4, first_break: null } },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Verify chain" }));
    await screen.findByText("The check did not finish");
    expect(screen.queryByText("Audit chain is broken")).toBeNull();
  });

  it("is not there for anyone else", async () => {
    const { calls } = renderPortal("/operator/audit", signedIn("owner"));
    await screen.findByText("Page not found");
    expect(calls.some((c) => c.includes("/admin/v1/"))).toBe(false);
  });
});
