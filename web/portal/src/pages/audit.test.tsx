// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderPortal, signedIn } from "../test/harness";

const event = { id: 7, seq: 7, time: "2026-01-01T00:00:00Z", actor: { kind: "user", email: "ann@acme.test" }, action: "membership.added", target: "tenants/t1/members/u2", hash: "abc123", data: { user_id: "u2", tenant_role: "member" } };
const names = { users: { u2: "Ben Okoro" } };

describe("an audit event", () => {
  it("opens and closes from a button that says whether it is open", async () => {
    renderPortal("/t/t1/audit", { ...signedIn("owner"), "GET /v1/tenants/t1/audit": { body: { items: [event], names } } });
    const button = await screen.findByRole("button", { name: "ann@acme.test added Ben Okoro as member." });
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
    renderPortal("/t/t1/audit", { ...signedIn("owner"), "GET /v1/tenants/t1/audit": { body: { items: [event], names } } });
    fireEvent.click(await screen.findByText("ann@acme.test", { selector: "td *" }));
    expect(screen.getByText(/abc123/)).toBeTruthy();
  });

  it("shows its code and target when it is open, and only then", async () => {
    renderPortal("/t/t1/audit", { ...signedIn("owner"), "GET /v1/tenants/t1/audit": { body: { items: [event], names } } });
    const row = (await screen.findByText(/added Ben Okoro/)).closest("tr")!;
    expect(row.textContent).not.toContain("membership.added");
    expect(row.textContent).not.toContain("tenants/t1");
    fireEvent.click(row);
    expect(within(row).getByText("membership.added")).toBeTruthy();
    expect(within(row).getByText("tenants/t1/members/u2")).toBeTruthy();
  });
});

describe("who did it, when an app says so", () => {
  it("names the app beside the person or the agent, and only there", async () => {
    const of = (id: number, action: string, actor: object) => ({ ...event, id, seq: id, action, actor, target: "", data: { summary: `Did ${id}` } });
    const items = [
      of(4, "app.event.notes.note.exported", { kind: "user", id: "u1", email: "ana@acme.test" }),
      of(3, "app.event.notes.note.exported", { kind: "agent", id: "b1", email: "", on_behalf_of: "u1" }),
      of(2, "app.event.notes.note.exported", { kind: "app", id: "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d01", email: "" }),
      of(1, "membership.shiny", { kind: "user", id: "u1", email: "ana@acme.test" }),
    ];
    renderPortal("/t/t1/audit", { ...signedIn("owner"), "GET /v1/tenants/t1/audit": { body: { items, names: { users: { u1: "Ana Silva" }, agents: { b1: "Report bot" }, apps: { notes: "Notes" } } } } });
    await screen.findByText(/Did 4/);
    const actors = [...document.querySelectorAll('td[data-label="Actor"]')].map((td) => td.textContent);
    expect(actors).toEqual(["Ana Silva, reported by Notes", "Report bot, reported by Notesagent", "Notesapp", "ana@acme.test"]);
  });
});

describe("the filter of the audit log", () => {
  it("offers kinds of events and asks for the names", async () => {
    const { calls } = renderPortal("/t/t1/audit", { ...signedIn("owner"), "GET /v1/tenants/t1/audit": { body: { items: [event], names } } });
    await screen.findByText(/added Ben Okoro/);
    expect(calls).toContain("GET /v1/tenants/t1/audit?limit=50&include=names");
    const what = screen.getByLabelText<HTMLSelectElement>("What");
    expect([...what.options].map((o) => o.text)).toEqual(["Everything", "People", "Access", "Apps", "Sign-in and security", "Agents", "Organisation"]);
    fireEvent.change(what, { target: { value: [...what.options].find((o) => o.text === "Agents")!.value } });
    await waitFor(() => expect(calls).toContain("GET /v1/tenants/t1/audit?limit=50&include=names&action=agent.%2Cassistant.%2Coutside_client."));
  });

  it("keeps an action typed into the address, and says so", async () => {
    const { calls } = renderPortal("/t/t1/audit?action=membership.", { ...signedIn("owner"), "GET /v1/tenants/t1/audit": { body: { items: [event], names } } });
    await screen.findByText(/added Ben Okoro/);
    expect(calls).toContain("GET /v1/tenants/t1/audit?limit=50&include=names&action=membership.");
    expect(screen.getByLabelText<HTMLSelectElement>("What").selectedOptions[0]!.text).toBe("Actions starting membership.");
  });
});
