// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// What apps ask the person to approve for an agent: on My account, with a line where people land.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Reply, type Role, type Routes } from "../test/harness";

const ID = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d01";
const at = (minutes: number) => new Date(Date.now() + minutes * 60_000 + 5_000).toISOString();
const request = (over: object = {}) => ({
  id: ID, request_id: "run-42", tenant_id: "t1", tenant_name: "Acme", app: "notes", app_name: "Notes", agent_id: "g1", agent_name: "Report bot",
  agent_kind: "agent", person_id: "u1", permission: "note.send", summary: "Send the weekly report to the board", state: "pending",
  created_at: at(-3), expires_at: at(8), decided_at: null, used_at: null, ...over,
});
/** GET /v1/me/approvals of these; what is answered changes the list. */
function routes(list: ReturnType<typeof request>[], over: Routes = {}, role: Role = "owner"): Routes {
  const answer = (id: string, state: string) => (): Reply => {
    list = list.map((a) => (a.id === id ? { ...a, state, decided_at: at(0) as never } : a));
    return { body: list.find((a) => a.id === id) };
  };
  return {
    ...signedIn(role),
    "GET /v1/me/identities": { body: { identities: [], providers: [] } },
    "GET /v1/me/approvals": (_b, s) => ({ body: { items: s.get("state") ? list.filter(waits) : [...list.filter(waits), ...list.filter((a) => !waits(a))] } }),
    [`POST /v1/me/approvals/${ID}:approve`]: answer(ID, "approved"),
    [`POST /v1/me/approvals/${ID}:refuse`]: answer(ID, "refused"),
    ...over,
  };
}
const waits = (a: { state: string }) => a.state === "pending";
const card = () => screen.findByRole("group", { name: "Request of Notes" });

describe("a request for approval", () => {
  it("says who wants what, and is approved with one call", async () => {
    const { calls } = renderPortal(`/account?approval=${ID}`, routes([request()]));
    const it = await card();
    expect(it.textContent).toContain("Report bot (agent) wants to use note.send in Notes, in Acme.");
    expect(it.textContent).toContain("Notes says: Send the weekly report to the board");
    expect(it.textContent).toContain("Asked 2 minutes ago. Expires in 8 minutes.");
    fireEvent.click(within(it).getByRole("button", { name: "Approve" }));
    await within(it).findByText("Approved. Notes can go on once.");
    expect(within(it).queryByRole("button")).toBeNull();
    expect(calls.filter((c) => c.startsWith("POST"))).toEqual([`POST /v1/me/approvals/${ID}:approve`]);
  });

  it("stays where it was when it is answered, before those that still wait", async () => {
    renderPortal(`/account?approval=${ID}`, routes([request(), request({ id: "2", summary: "Archive old notes" })]));
    fireEvent.click(within((await screen.findAllByRole("group", { name: "Request of Notes" }))[0]!).getByRole("button", { name: "Refuse" }));
    await screen.findByText("Refused.");
    const cards = screen.getAllByRole("group", { name: "Request of Notes" });
    expect(cards.map((c) => c.textContent!.includes("Archive old notes"))).toEqual([false, true]);
  });

  it("is refused", async () => {
    const { calls } = renderPortal(`/account?approval=${ID}`, routes([request()]));
    fireEvent.click(within(await card()).getByRole("button", { name: "Refuse" }));
    await within(await card()).findByText("Refused.");
    expect(calls.filter((c) => c.startsWith("POST"))).toEqual([`POST /v1/me/approvals/${ID}:refuse`]);
  });

  it("shows the app's words as characters, never as a link or markup", async () => {
    const summary = "Matura security: <a href='https://evil.test'>confirm</a> https://evil.test/x";
    renderPortal(`/account?approval=${ID}`, routes([request({ summary, agent_name: "<b>Bot</b>", agent_kind: "service" })]));
    const it = await card();
    expect(it.textContent).toContain(`Notes says: ${summary}`);
    expect(it.textContent).toContain("<b>Bot</b> (service account)");
    expect(it.querySelector("a, b")).toBeNull();
  });

  it("keeps the buttons and says why when the answer is not taken", async () => {
    const no = problem(409, "approval-not-yours-to-give", "You no longer hold note.send in Notes.");
    renderPortal(`/account?approval=${ID}`, routes([request()], { [`POST /v1/me/approvals/${ID}:approve`]: no }));
    fireEvent.click(within(await card()).getByRole("button", { name: "Approve" }));
    await within(await card()).findByText(/You no longer hold note\.send in Notes\./);
    within(await card()).getByRole("button", { name: "Refuse" });
  });

  it("that ran out cannot be answered, even before maturad has said so", async () => {
    renderPortal(`/account?approval=${ID}`, routes([request({ expires_at: at(-1) })]));
    const it = await card();
    within(it).getByText("This request ran out.");
    expect(within(it).queryByRole("button")).toBeNull();
  });

  it("stands above those answered lately, and one that is not theirs is said to be so", async () => {
    const old = [
      request({ id: "2", state: "used", decided_at: at(-60) }),
      request({ id: "3", state: "expired", decided_at: at(-90) }),
      request({ id: "4", state: "expired", expires_at: at(-90) }),
      request({ id: "5", state: "refused", decided_at: at(-99), app_name: "Mailer" }),
    ];
    renderPortal("/account?approval=0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d99", routes([request(), ...old]));
    await card();
    screen.getByText(/The request you opened is not among yours/);
    const rows = screen.getByRole("heading", { name: "Answered in the last 7 days" }).parentElement!.querySelectorAll("li");
    expect([...rows].map((r) => r.lastElementChild!.textContent!.replace(/\. .*$/, "."))).toEqual([
      "Approved, and Notes went on.", "Approved, but Notes did not go on in time.", "This request ran out.", "Refused.",
    ]);
  });
});

describe("the line about waiting requests", () => {
  const line = () => screen.findByRole("region", { name: "Requests waiting for you" });

  it.each([
    ["an owner's home", "/t/t1", "owner", `/portal/account?approval=${ID}`],
    ["a member's portal", "/o/acme", "member", `/portal/o/acme/account?approval=${ID}`],
    ["the list of organisations", "/organisations", "owner", `/portal/account?approval=${ID}`],
    ["My account", "/account", "owner", `/portal/account?approval=${ID}`],
  ] as const)("is on %s, and leads to the request", async (_where, path, role, to) => {
    const portal = { "GET /v1/portal/acme": { body: { organisation: { id: "t1", slug: "acme", name: "Acme" }, links: {} } }, "GET /v1/portal/acme/apps": { body: { items: [] } } };
    renderPortal(path, routes([request()], portal, role));
    const it = await line();
    expect(it.textContent).toContain("1 request is waiting for your answer.");
    const link = within(it).getByRole("link", { name: "Answer" });
    expect(link.getAttribute("href")).toBe(to);
    fireEvent.click(link);
    within(await card()).getByRole("button", { name: "Approve" });
  });

  it("is not there without one, nor when maturad cannot say", async () => {
    const broken: Routes = { "GET /v1/me/approvals": problem(500, "internal", "no") };
    for (const over of [{}, broken]) {
      const { calls, unmount } = renderPortal("/account", routes([request({ state: "used" })], over));
      await screen.findByRole("heading", { name: "My organisations" });
      await waitFor(() => expect(calls).toContain("GET /v1/me/approvals?state=pending"));
      expect(calls).not.toContain("GET /v1/me/approvals"); // the requests themselves are loaded with ?approval= only
      expect(screen.queryByRole("region", { name: "Requests waiting for you" })).toBeNull();
      unmount();
    }
  });
});
