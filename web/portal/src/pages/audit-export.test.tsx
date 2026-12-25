// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The audit log's export and its streaming destinations.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { dayRange } from "../app/queries";
import { createApiClient } from "../lib/api";
import { problem, renderPortal, signedIn, type Role, type Routes } from "../test/harness";

const sink = (over: Record<string, unknown> = {}) => ({ id: "k1", url: "https://siem.test/hook", status: "failing", cursor: 0, attempts: 3, next_attempt_at: "2026-02-01T10:00:00Z", last_status: null, last_error: "unreachable", delivered: 0, created_at: "2026-01-01T00:00:00Z", ...over });

function routes(role: Role, over: Routes = {}): Routes {
  return {
    ...signedIn(role),
    "GET /v1/tenants/t1/audit": { body: { items: [] } },
    "GET /v1/tenants/t1/audit/export": { body: { seq: 1 } },
    "GET /v1/tenants/t1/audit/sinks": { body: { items: [sink()] } },
    ...over,
  };
}

afterEach(() => vi.restoreAllMocks());

describe("exporting the audit log", () => {
  it("downloads the chosen days, the last one included, and lists the same days", async () => {
    const saved: string[] = [];
    URL.createObjectURL = vi.fn(() => "blob:x");
    URL.revokeObjectURL = vi.fn();
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
      saved.push(this.download);
    });
    const { calls } = renderPortal("/t/t1/audit", routes("owner"));
    fireEvent.change(await screen.findByLabelText("From"), { target: { value: "2026-03-01" } });
    fireEvent.change(screen.getByLabelText("To"), { target: { value: "2026-03-31" } });
    fireEvent.click(screen.getByRole("button", { name: "Export" }));
    await waitFor(() => expect(saved).toEqual(["audit-acme-from-2026-03-01-to-2026-03-31.ndjson"]));
    const range = new URLSearchParams({ from: new Date(2026, 2, 1).toISOString(), to: new Date(2026, 3, 1).toISOString() }).toString();
    expect(calls).toContain(`GET /v1/tenants/t1/audit/export?${range}`);
    await waitFor(() => expect(calls).toContain(`GET /v1/tenants/t1/audit?limit=50&include=names&${range}`));
  });

  it("has no range without dates", () => {
    expect(dayRange("", "")).toEqual({ from: "", to: "" });
  });

  it("fails when the reply is cut off, rather than saving what arrived", async () => {
    const body = new ReadableStream({
      start(c) {
        c.enqueue(new TextEncoder().encode('{"seq":1}\n'));
        c.error(new TypeError("connection lost"));
      },
    });
    const api = createApiClient({ auth: { headers: async () => ({}), reauthenticate: () => false }, fetch: async () => new Response(body) });
    await expect(api.download("/v1/tenants/t1/audit/export")).rejects.toThrow("cut off");
  });
});

describe("streaming destinations", () => {
  const open = async () => fireEvent.click(await screen.findByRole("tab", { name: "Streaming destinations" }));

  it("shows a failing destination's last error, pauses and deletes it", async () => {
    const sent: unknown[] = [];
    const { calls } = renderPortal(
      "/t/t1/audit",
      routes("admin", {
        "PATCH /v1/tenants/t1/audit/sinks/k1": (body) => {
          sent.push(body);
          return { body: sink({ status: "disabled" }) };
        },
        "DELETE /v1/tenants/t1/audit/sinks/k1": { status: 204 },
      }),
    );
    await open();
    const row = await screen.findByRole("row", { name: /siem.test/ });
    expect(row.textContent).toContain("unreachable");
    expect(row.textContent).toContain("3 failed attempts");
    fireEvent.click(within(row).getByRole("button", { name: "Pause" }));
    await screen.findByText("Delivery paused");
    expect(sent).toEqual([{ status: "disabled" }]);
    fireEvent.click(within(row).getByRole("button", { name: "Delete" }));
    expect(calls).not.toContain("DELETE /v1/tenants/t1/audit/sinks/k1");
    fireEvent.click(screen.getAllByRole("button", { name: "Delete" }).at(-1)!);
    await screen.findByText("Destination deleted");
  });

  it("adds one, showing the signing secret once, or the server's reason", async () => {
    let refuse = true;
    const sent: unknown[] = [];
    renderPortal(
      "/t/t1/audit",
      routes("owner", {
        "POST /v1/tenants/t1/audit/sinks": (body) => {
          sent.push(body);
          if (refuse) return problem(422, "invalid", "webhook url must be an https:// URL without credentials");
          return { status: 201, body: sink({ id: "k2", secret: "whsec_abc", status: "active", last_error: null }) };
        },
      }),
    );
    await open();
    fireEvent.click(await screen.findByRole("button", { name: "Add destination" }));
    fireEvent.change(screen.getByLabelText("URL"), { target: { value: "ftp://x" } });
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    await screen.findByText(/must be an https/);
    refuse = false;
    fireEvent.change(screen.getByLabelText("URL"), { target: { value: "https://siem.test/two" } });
    fireEvent.click(screen.getByLabelText("Also send the events recorded so far"));
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    expect(((await screen.findByLabelText("Signing secret")) as HTMLInputElement).value).toBe("whsec_abc");
    expect(sent.at(-1)).toEqual({ url: "https://siem.test/two", backfill: true });
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByLabelText("Signing secret")).toBeNull());
  });
});
