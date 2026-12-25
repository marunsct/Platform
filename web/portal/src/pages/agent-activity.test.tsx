// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The activity of an agent (?agent= on the Agents page): what it did, for whom, what was refused, what people decided.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderPortal, signedIn, type Role, type Routes } from "../test/harness";
import type { AuditEvent } from "../lib/types";
import { activityCsv, CSV_ROWS } from "./agents/activityCsv";

const agent = { id: "a1", tenant_id: "t1", name: "Report bot", kind: "agent", client_id: "agent-3f9c", status: "active", consent: "required", owner_id: "u1", last_token_at: new Date(Date.now() - 180_000).toISOString(), version: 1, grants: [{ id: "g1", app: "notes", role: "sender", status: "active", subject_id: "a1" }] };
const names = { users: { u2: "Ben" }, agents: { a1: "Report bot" }, apps: { notes: "Notes" } };
let seq = 0;
const event = (action: string, data: object = {}, more: object = {}): AuditEvent =>
  ({ id: ++seq, seq, tenant_id: "t1", time: "2026-12-12T09:00:00Z", actor: { kind: "agent", id: "a1", email: "", on_behalf_of: "u2" }, action, target: "tenants/t1/agents/a1", request_id: "r1", ip: "", user_agent: "", data, prev_hash: "", hash: "", ...more }) as AuditEvent;
const sent = event("app.event.notes.report.sent", { app: "notes", summary: "Sent the report", outcome: "ok" });
const blocked = event("app.event.notes.report.deleted", { app: "notes", summary: "Delete a report", outcome: "refused" });
const token = event("agent.token_refused", { reason: "consent_required", user_id: "u2", delegated: true });
const made = event("workspace.created", { name: "Sales", workspace_id: "w1" });

function open(role: Role = "owner", path = "/t/t1/agents?agent=a1", over: Routes = {}) {
  const asked: string[] = [];
  let consents = [{ id: "c1", user_id: "u2", permissions: null, granted_at: "2026-12-01T00:00:00Z", expires_at: null }];
  const view = renderPortal(path, {
    ...signedIn(role),
    "GET /v1/tenants/t1/agents": { body: { items: [agent] } },
    "GET /v1/tenants/t1/members": { body: { items: [{ user_id: "u1", display_name: "Ann" }, { user_id: "u2", display_name: "Ben" }] } },
    "GET /v1/tenants/t1/audit": (_b, s) => {
      asked.push(s.toString());
      return { body: { items: s.get("outcome") === "refused" ? [blocked, token] : s.get("action") === "app.event." ? [sent, blocked] : [sent, blocked, token, made], names, next_cursor: null } };
    },
    "GET /v1/tenants/t1/agents/a1/consents": () => ({ body: { items: consents } }),
    "DELETE /v1/tenants/t1/agents/a1/consents/c1": () => ((consents = []), { status: 204 }),
    "GET /v1/tenants/t1/agents/a1/oversight": { body: { names, items: [
      { id: "o1", kind: "approval", person_id: "u2", app: "notes", action: "send the weekly report", answered_in_matura: true, occurred_at: "2026-12-12T09:00:00Z" },
      { id: "o2", kind: "stop", person_id: "u2", app: "notes", action: "<b>mailing</b> everyone", answered_in_matura: false, occurred_at: "2026-12-11T09:00:00Z" },
    ] } },
    ...over,
  });
  return { ...view, asked };
}
/** What a tab of the drawer shows. */
const tab = (d: ReturnType<typeof within>, name: string) => {
  fireEvent.click(d.getByRole("tab", { name }));
  return within(d.getByRole("tabpanel", { name }));
};
const drawer = async () => within(await screen.findByRole("dialog", { name: "Activity of Report bot" }));

describe("an agent's activity", () => {
  it("opens from the address and shows what it did, for whom it acts and what people decided", async () => {
    const { asked } = open();
    const d = await drawer();
    const did = tab(d, "What it did");
    expect(await did.findByText("Notes: Report bot (agent) for Ben: Sent the report.")).toBeTruthy();
    expect(did.getByText("A token for the agent Report bot to act for Ben was refused: consent required.")).toBeTruthy();
    expect(asked[0]).toContain("actor=a1");
    expect(d.getByText("3 minutes ago")).toBeTruthy();
    expect(await d.findByText("Ann")).toBeTruthy();
    const acts = tab(d, "Acts for");
    expect((await acts.findByText("Ben")).parentElement!.textContent).toBe("Beneverything both may do, with no end");
    const decided = tab(d, "People's decisions");
    expect((await decided.findByText("send the weekly report")).parentElement!.textContent).toBe("Ben approved: send the weekly report");
    expect(decided.getByText("<b>mailing</b> everyone")).toBeTruthy(); // an app's text stays text
    expect(decided.getByText(/answered at Matura/)).toBeTruthy();
    expect(decided.getByText(/reported by the app/)).toBeTruthy();
  });

  it("opens from the row and from the name, and leaves the address when closed", async () => {
    const { router } = open("owner", "/t/t1/agents");
    fireEvent.click(await screen.findByRole("button", { name: "Activity" }));
    fireEvent.click((await drawer()).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Activity of Report bot" })).toBeNull());
    expect(router.state.location.search).toEqual({});
    fireEvent.click(screen.getByRole("button", { name: "Report bot" }));
    await drawer();
    expect(router.state.location.search).toEqual({ agent: "a1" });
  });

  it("narrows to what was refused, by Matura and by apps, and to what was done at Matura", async () => {
    const { asked } = open();
    const did = tab(await drawer(), "What it did");
    await did.findByText(/Sent the report/);
    fireEvent.change(did.getByRole("combobox", { name: "Show" }), { target: { value: "refused" } });
    await waitFor(() => expect(did.queryByText(/Sent the report/)).toBeNull());
    expect(asked.at(-1)).toContain("outcome=refused");
    expect(did.getByText("Notes: Report bot (agent) for Ben: Delete a report (refused).")).toBeTruthy();
    expect(did.getByText(/A token for the agent Report bot/)).toBeTruthy();
    fireEvent.change(did.getByRole("combobox", { name: "Show" }), { target: { value: "matura" } });
    expect(await did.findByText(/Sales/)).toBeTruthy();
    expect(did.queryByText(/^Notes:/)).toBeNull();
  });

  it("withdraws what a person allowed, after asking", async () => {
    const { calls } = open();
    const acts = tab(await drawer(), "Acts for");
    await acts.findByText("Ben");
    fireEvent.click(acts.getByRole("button", { name: "Withdraw what Ben allowed" }));
    const ask = within(await screen.findByRole("dialog", { name: "Stop Report bot acting for Ben?" }));
    fireEvent.click(ask.getByRole("button", { name: "Withdraw" }));
    expect(await acts.findByText("Nobody has allowed it to act for them.")).toBeTruthy();
    expect(calls).toContain("DELETE /v1/tenants/t1/agents/a1/consents/c1");
  });

  it("says why it may be empty, and what became of an agent that is not here", async () => {
    const none = { body: { items: [], next_cursor: null } };
    const { unmount } = open("owner", undefined, { "GET /v1/tenants/t1/audit": none });
    expect(await (await drawer()).findByText(/^Nothing yet\./)).toBeTruthy();
    unmount();
    open("owner", "/t/t1/agents?agent=gone", { "GET /v1/tenants/t1/audit": none });
    expect(await screen.findByText("It may have been deleted. What was recorded of it stays.")).toBeTruthy();
  });
});

describe("the CSV of an agent's activity", () => {
  const lines = (events: AuditEvent[], n = names) => activityCsv(events, n).trimEnd().split("\r\n");

  it("has a row for each event", () => {
    const [head, ...rows] = lines([sent, token]);
    expect(head).toBe('\ufeff"Time","What happened","Action","For","App","Outcome","Request"');
    expect(rows).toEqual([
      '"2026-12-12T09:00:00Z","Notes: Report bot (agent) for Ben: Sent the report.","app.event.notes.report.sent","Ben","Notes","ok","r1"',
      '"2026-12-12T09:00:00Z","A token for the agent Report bot to act for Ben was refused: consent required.","agent.token_refused","Ben","","refused","r1"',
    ]);
  });

  it("holds no formula and no cell that breaks out of its quotes", () => {
    for (const name of ["=HYPERLINK(1)", "+1", "-1", "@SUM(1)", " =1", "\uff1d1"]) {
      const row = lines([sent], { ...names, users: { u2: name }, apps: { notes: name } })[1]!;
      expect(row).toContain(`"'${name}"`);
      expect(row).not.toContain(`,"${name}"`);
    }
    expect(lines([sent], { ...names, users: { u2: 'a","=1' } })[1]).toContain('"a"",""=1"');
  });

  it("holds 1,000 rows at most", () => {
    expect(lines(Array.from({ length: CSV_ROWS + 5 }, () => sent))).toHaveLength(CSV_ROWS + 1);
  });
});
