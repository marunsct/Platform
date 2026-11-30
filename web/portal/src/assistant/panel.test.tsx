// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The assistant in the portal: off, asking and answering, proposals and their confirmation, and what happens when
// things go wrong.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createApiClient } from "../lib/api";
import { problem, renderPortal, signedIn, type Role, type Routes } from "../test/harness";

const BASE = "/v1/tenants/t1/assistant";
const TURN = `POST ${BASE}/conversations/c1/turns`;
const on = { enabled: true, label: "Model: Llama, running on this installation", level: "all", turns_left_today: 150, max_message_chars: 8000 };
const conversation = { id: "c1", title: "", created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z", expires_at: "2027-01-01T00:00:00Z" };

const sse = (...events: [string, unknown][]) => events.map(([type, data]) => `event: ${type}\ndata: ${JSON.stringify(data)}\n\n`).join("");
const done: [string, unknown] = ["done", { message_id: "m2", stop: "end" }];

const action = (id: string, more: Record<string, unknown> = {}, card: Record<string, unknown> = {}) => {
  const cls = (more.class as string) ?? "change";
  return {
    id,
    turn_seq: 1,
    operation_id: "createWorkspace",
    class: cls,
    state: "proposed",
    expires_at: new Date(Date.now() + 600_000).toISOString(),
    card: { title: `Create the workspace ${id}`, summary: "A workspace is added.", operation_id: "createWorkspace", class: cls, method: "POST", path: "/v1/tenants/t1/workspaces", body: { name: id }, tainted: false, reason: "You asked for it.", ...card },
    ...more,
  };
};

const routes = (more: Routes = {}, role: Role = "owner"): Routes => ({
  ...signedIn(role),
  "GET /v1/assistant": { body: on },
  [`POST ${BASE}/conversations`]: { status: 201, body: conversation },
  "GET /v1/tenants/t1/members": { body: { items: [] } },
  "GET /v1/tenants/t1/grants": { body: { items: [] } },
  "GET /v1/tenants/t1/signup-links": { body: { items: [] } },
  ...more,
});

async function openPanel(r: Routes) {
  const view = renderPortal("/t/t1/members", r);
  fireEvent.click(await screen.findByRole("button", { name: "Assistant" }));
  const box = await screen.findByRole("textbox", { name: "Message to the assistant" });
  return { ...view, box };
}

function ask(box: HTMLElement, text: string) {
  fireEvent.change(box, { target: { value: text } });
  fireEvent.keyDown(box, { key: "Enter" });
}

const log = () => screen.getByRole("log", { name: "Conversation" });

beforeEach(() => localStorage.clear());
afterEach(() => vi.unstubAllGlobals());

describe("where the assistant is off", () => {
  it.each(["installation", "organisation", "unavailable", "plan", "inactive"])("shows nothing and asks nothing more (%s)", async (reason) => {
    const view = renderPortal("/t/t1/members", routes({ "GET /v1/assistant": { body: { enabled: false, reason } } }));
    await screen.findByRole("heading", { level: 1, name: "Members" });
    await waitFor(() => expect(view.calls).toContain("GET /v1/assistant?tenant=t1"));
    fireEvent.keyDown(document.body, { key: "j", ctrlKey: true });
    expect(screen.queryByRole("button", { name: "Assistant" })).toBeNull();
    expect(screen.queryByRole("textbox", { name: "Message to the assistant" })).toBeNull();
    expect(view.calls.filter((c) => c.includes("assistant"))).toEqual(["GET /v1/assistant?tenant=t1"]);
  });
});

describe("the panel", () => {
  it("opens with Ctrl J, asks what is needed, says where answers come from once, and closes", async () => {
    renderPortal("/t/t1/members", routes());
    await screen.findByRole("button", { name: "Assistant" });
    fireEvent.keyDown(document.body, { key: "j", ctrlKey: true });
    await screen.findByText("What do you need?");
    expect(screen.getByRole("button", { name: "Invite someone" })).toBeTruthy();
    expect(screen.getByText(on.label)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Got it" }));
    expect(screen.queryByText(on.label)).toBeNull();
    expect(localStorage.getItem("matura.portal.assistant.seen.t1")).toBe("1");
    fireEvent.click(screen.getByRole("button", { name: "Close assistant" }));
    await waitFor(() => expect(screen.queryByText("What do you need?")).toBeNull());
  });

  it("is docked beside the page on a wide window", async () => {
    vi.stubGlobal("matchMedia", () => ({ matches: true, addEventListener() {}, removeEventListener() {} }));
    await openPanel(routes());
    const aside = screen.getByRole("complementary", { name: "Assistant" });
    expect(aside.closest("dialog")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Close assistant" }));
    expect(aside.hidden).toBe(true);
  });

  it("offers a member questions only", async () => {
    await openPanel(routes({}, "member"));
    expect(screen.getByRole("button", { name: "Who are the owners?" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Invite someone" })).toBeNull();
  });

  it("shows the answer as it arrives, with its sources, and links only to what was cited", async () => {
    const url = "https://docs.test/guide.md#invite";
    const view = await openPanel(
      routes({
        [TURN]: {
          raw: sse(
            ["tool", { name: "search_docs", state: "done", label: "Searching the documentation" }],
            ["text", { text: `Read [the guide](${url}), [Invitations](/t/$tid/invitations) ` }],
            ["text", { text: "and not [this](https://evil.test/)." }],
            ["citations", [{ id: "s1", title: "How to invite people", path: "guide.md", url }]],
            ["usage", { input_tokens: 1, output_tokens: 1, tool_calls: 1 }],
            done,
          ),
        },
      }),
    );
    ask(view.box, "How do I invite someone?");
    const guide = await within(log()).findByRole("link", { name: "the guide" });
    expect(guide.getAttribute("href")).toBe(url);
    expect(guide.getAttribute("rel")).toContain("noopener");
    expect(within(log()).getByRole("link", { name: "Invitations" }).getAttribute("href")).toBe("/portal/t/t1/invitations");
    expect(within(log()).getByRole("link", { name: "How to invite people" }).getAttribute("href")).toBe(url);
    expect(within(log()).queryByRole("link", { name: "this" })).toBeNull();
    expect(within(log()).getByText("How do I invite someone?")).toBeTruthy();
    expect((view.box as HTMLTextAreaElement).value).toBe("");
    // the panel adds no live region of its own beside the log
    expect(within(log()).queryByRole("status")).toBeNull();
    expect(within(log()).queryByRole("alert")).toBeNull();
  });

  it("asks back with choices as buttons, and sends the one chosen", async () => {
    const sent: unknown[] = [];
    let n = 0;
    const view = await openPanel(
      routes({
        [TURN]: (body) => {
          sent.push(body);
          return { raw: n++ ? sse(["text", { text: "Thank you." }], done) : sse(["ask", { question: "Which role?", choices: ["admin", "member"] }], done) };
        },
      }),
    );
    ask(view.box, "Invite ben@acme.test");
    fireEvent.click(await screen.findByRole("button", { name: "admin" }));
    await screen.findByText("Thank you.");
    expect(sent).toEqual([
      { message: "Invite ben@acme.test", page: "/t/$tid/members" },
      { message: "admin", page: "/t/$tid/members" },
    ]);
    expect(screen.queryByRole("button", { name: "member" })).toBeNull();
    expect(view.calls.filter((c) => c === `POST ${BASE}/conversations`)).toHaveLength(1);
  });

  it("takes away what a declined answer had shown", async () => {
    const view = await openPanel(routes({ [TURN]: { raw: sse(["text", { text: "Half an answer" }], ["error", { code: "declined", detail: "The model declined to answer this." }], done) } }));
    ask(view.box, "Something");
    await screen.findByText("The model declined to answer this.");
    expect(screen.queryByText("Half an answer")).toBeNull();
  });

  it("stops showing an answer when asked, showing what the tools were doing until then", async () => {
    let stream!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        stream = c;
        c.enqueue(new TextEncoder().encode(sse(["tool", { name: "read", state: "running", label: "List members" }])));
      },
    });
    const view = await openPanel(routes({ [TURN]: { raw: body } }));
    ask(view.box, "Who is here?");
    await screen.findByText("List members…");
    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    // what a browser does to the body of a request that is aborted
    act(() => stream.error(new DOMException("aborted", "AbortError")));
    await screen.findByText("Stopped. The assistant may still finish the answer.");
    expect(screen.queryByText("List members…")).toBeNull();
    expect(screen.getByRole("button", { name: "Send" })).toBeTruthy();
  });

  it("offers buttons that open a page or an app, an app's only at a web address", async () => {
    const view = await openPanel(
      routes({
        [TURN]: {
          raw: sse(
            ["handoff", { kind: "page", page: "/t/t1/sso", label: "Single sign-on", fields: { domain: "acme.test" } }],
            ["handoff", { kind: "app", url: "javascript:alert(1)", label: "Open Bad" }],
            ["handoff", { kind: "app", url: "https://canvas.test/", label: "Open Canvas" }],
            done,
          ),
        },
      }),
    );
    ask(view.box, "Set up single sign-on");
    const open = await screen.findByRole("button", { name: "Open Single sign-on" });
    expect(screen.getByText("acme.test")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Open Canvas" }).getAttribute("href")).toBe("https://canvas.test/");
    expect(screen.queryByRole("link", { name: "Open Bad" })).toBeNull();
    fireEvent.click(open);
    await waitFor(() => expect(view.router.state.location.pathname).toMatch(/\/t\/t1\/sso$/));
  });

  it("reads the conversation again when the stream drops", async () => {
    let reads = 0;
    const user = { id: "m1", seq: 1, role: "user", content: "Who are the owners?", citations: [] };
    const view = await openPanel(
      routes({
        [TURN]: { raw: sse(["text", { text: "The own" }]) }, // no done
        [`GET ${BASE}/conversations/c1`]: () => ({
          body: {
            conversation,
            actions: [],
            messages: reads++ ? [user, { id: "m2", seq: 3, role: "assistant", content: "Ann is the owner.", citations: [] }] : [user, { id: "mt", seq: 2, role: "tool", content: "read members", citations: [] }],
          },
        }),
      }),
    );
    ask(view.box, "Who are the owners?");
    await screen.findByText(/The connection dropped before the answer arrived/);
    expect(screen.queryByText("read members")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    await screen.findByText("Ann is the owner.");
  });

  it.each([
    [problem(422, "secret-in-message", "the message seems to contain a token"), /seems to contain a token/],
    [problem(429, "rate-limited", "too many messages; wait a moment", { "Retry-After": "7" }), /Try again in 7 seconds/],
    [problem(402, "plan-limit", "the organisation's plan allows no more assistant use this month"), /allows no more assistant use/],
    [problem(503, "assistant-budget", "the assistant is unavailable until tomorrow"), /unavailable until tomorrow/],
  ])("gives the message back when it is refused", async (reply, said) => {
    const view = await openPanel(routes({ [TURN]: reply }));
    ask(view.box, "Hello there");
    await within(log()).findByText(said);
    expect(within(log()).queryByText("Hello there")).toBeNull();
    expect((view.box as HTMLTextAreaElement).value).toBe("Hello there");
  });

  it("offers a new conversation when one is too long", async () => {
    const view = await openPanel(routes({ [TURN]: problem(409, "conversation-too-long", "this conversation is long; start a new one to go on") }));
    ask(view.box, "More");
    fireEvent.click(await screen.findByRole("button", { name: "Start a new conversation" }));
    await screen.findByText("What do you need?");
  });

  it("does not send what looks like a key", async () => {
    const view = await openPanel(routes());
    ask(view.box, "my token is eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJlZ29lcw");
    await screen.findByText(/looks like a key or token/);
    expect(view.calls.filter((c) => c.startsWith("POST"))).toEqual([]);
  });

  it("lists the person's conversations, opens one and deletes them", async () => {
    const view = await openPanel(
      routes({
        [`GET ${BASE}/conversations`]: { body: { items: [{ ...conversation, title: "Owners" }] } },
        [`GET ${BASE}/conversations/c1`]: { body: { conversation, actions: [], messages: [{ id: "m1", seq: 1, role: "user", content: "Who owns Acme?", citations: [] }, { id: "m2", seq: 2, role: "assistant", content: "Ann.", citations: [] }] } },
        [`DELETE ${BASE}/conversations`]: { body: { deleted: 1 } },
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "History" }));
    fireEvent.click(await screen.findByRole("button", { name: /^Owners/ }));
    await screen.findByText("Ann.");
    fireEvent.click(screen.getByRole("button", { name: "History" }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete all" }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete" }));
    await waitFor(() => expect(view.calls).toContain(`DELETE ${BASE}/conversations`));
    fireEvent.click(screen.getByRole("button", { name: "History" }));
    await screen.findByText("What do you need?");
  });

  it("is offered by the command palette, which hands it what was typed", async () => {
    renderPortal("/t/t1/members", routes());
    await screen.findByRole("button", { name: "Assistant" });
    fireEvent.keyDown(document.body, { key: "k", ctrlKey: true });
    fireEvent.change(await screen.findByRole("combobox", { name: "Search pages and actions" }), { target: { value: "why can Ben not sign in" } });
    fireEvent.click(await screen.findByRole("option", { name: /Ask the assistant: why can Ben not sign in/ }));
    const box = (await screen.findByRole("textbox", { name: "Message to the assistant" })) as HTMLTextAreaElement;
    expect(box.value).toBe("why can Ben not sign in");
  });
});

describe("proposed changes", () => {
  const proposing = (actions: unknown[], more: Routes = {}) => routes({ [TURN]: { raw: sse(...actions.map((a): [string, unknown] => ["action", a]), done) }, ...more });

  it("run only once confirmed, show a one-time value once and keep nothing of it", async () => {
    const a = action("a1", { operation_id: "createAgent" });
    const bodies: unknown[] = [];
    const view = await openPanel(
      proposing([a], {
        [`POST ${BASE}/actions/a1:confirm`]: (body) => {
          bodies.push(body);
          return { body: { action: { ...a, state: "done" }, status: 201, body: { client_id: "agent-1", client_secret: "shh-once" }, problem: null } };
        },
      }),
    );
    ask(view.box, "Create an agent");
    const card = await screen.findByRole("group", { name: "Proposed change: Create the workspace a1" });
    expect(within(card).getByText("A workspace is added.")).toBeTruthy();
    expect(within(card).getByText("The assistant's explanation:")).toBeTruthy();
    expect(view.calls.some((c) => c.includes(":confirm"))).toBe(false);
    const reads = view.calls.filter((c) => c.startsWith("GET /v1/tenants/t1/members")).length;
    fireEvent.click(within(card).getByRole("button", { name: "Confirm" }));
    await screen.findByDisplayValue("shh-once");
    expect(screen.getByDisplayValue("agent-1")).toBeTruthy();
    expect(bodies).toEqual([undefined]);
    // the page behind is read again
    await waitFor(() => expect(view.calls.filter((c) => c.startsWith("GET /v1/tenants/t1/members")).length).toBeGreaterThan(reads));
    fireEvent.click(screen.getByRole("button", { name: "I have copied it" }));
    await waitFor(() => expect(screen.queryByDisplayValue("shh-once")).toBeNull());
    expect(within(card).getByText("Done.")).toBeTruthy();
    const kept = JSON.stringify([view.qc.getQueryCache().getAll().map((q) => q.state.data), view.qc.getMutationCache().getAll().map((m) => m.state), { ...localStorage }]);
    expect(kept).not.toContain("shh-once");
    expect(document.body.innerHTML).not.toContain("shh-once");
  });

  it("want the word typed when sensitive, warn when tainted, and can be cancelled", async () => {
    const sensitive = action("s1", { class: "sensitive" }, { confirm: "mia@acme.test", tainted: true, warning: "This suggestion came after reading content from your organisation's data. Check that it is what you asked for." });
    const other = action("s2", { class: "sensitive" }, { confirm: "acme" });
    const bodies: unknown[] = [];
    const view = await openPanel(
      proposing([sensitive, other], {
        [`POST ${BASE}/actions/s1:confirm`]: (body) => {
          bodies.push(body);
          return { body: { action: { ...sensitive, state: "failed", result_status: 403 }, status: 403, body: null, problem: { detail: "you do not have permission to do this" } } };
        },
        [`POST ${BASE}/actions/s2:cancel`]: { body: { ...other, state: "cancelled" } },
      }),
    );
    ask(view.box, "Remove Mia");
    const card = await screen.findByRole("group", { name: /s1$/ });
    expect(within(card).getByText(/after reading content/)).toBeTruthy();
    const confirm = within(card).getByRole("button", { name: "Confirm" }) as HTMLButtonElement;
    expect(confirm.disabled).toBe(true);
    expect(screen.queryByRole("button", { name: /Confirm all/ })).toBeNull();
    fireEvent.change(within(card).getByLabelText("Type mia@acme.test to confirm"), { target: { value: "Mia@acme.test " } });
    fireEvent.click(confirm);
    await within(card).findByText("You do not have permission to do this.");
    expect(bodies).toEqual([{ typed: "Mia@acme.test" }]);
    const second = screen.getByRole("group", { name: /s2$/ });
    fireEvent.click(within(second).getByRole("button", { name: "Cancel" }));
    await within(second).findByText("Cancelled. Nothing was changed.");
  });

  it("say when the record changed, and offer to propose again", async () => {
    const a = action("v1");
    const view = await openPanel(
      proposing([a], { [`POST ${BASE}/actions/v1:confirm`]: { body: { action: { ...a, state: "failed", result_status: 412 }, status: 412, body: null, problem: { detail: "version mismatch" } } } }),
    );
    ask(view.box, "Rename it");
    fireEvent.click(await screen.findByRole("button", { name: "Confirm" }));
    await screen.findByText("The record changed since this was proposed.");
    expect(screen.getByRole("button", { name: "Propose it again" })).toBeTruthy();
  });

  it("of one answer can be confirmed together, listed", async () => {
    const list = [action("w1"), action("w2")];
    const bodies: unknown[] = [];
    const view = await openPanel(
      proposing(list, {
        [`POST ${BASE}/actions:confirm`]: (body) => {
          bodies.push(body);
          return { body: { complete: true, results: list.map((a) => ({ action: { ...a, state: "done" }, status: 201, body: {}, problem: null })) } };
        },
      }),
    );
    ask(view.box, "Create two workspaces");
    const together = await screen.findByRole("list", { name: "Changes confirmed together" });
    expect(within(together).getAllByRole("listitem")).toHaveLength(2);
    fireEvent.click(screen.getByRole("button", { name: "Confirm all 2 changes" }));
    await waitFor(() => expect(screen.getAllByText("Done.")).toHaveLength(2));
    expect(bodies).toEqual([{ ids: ["w1", "w2"] }]);
  });

  it("expire", async () => {
    const view = await openPanel(proposing([action("e1", { expires_at: new Date(Date.now() + 50).toISOString() })]));
    ask(view.box, "Create a workspace");
    await screen.findByRole("group", { name: /e1$/ });
    await act(() => new Promise((r) => setTimeout(r, 80)));
    expect(screen.getByText(/This suggestion has expired/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Confirm" })).toBeNull();
  });
});

describe("a streamed request", () => {
  it("carries no Idempotency-Key and hands back the reply", async () => {
    const seen: RequestInit[] = [];
    const api = createApiClient({
      auth: { headers: async () => ({}), reauthenticate: () => true },
      fetch: (async (_: unknown, init: RequestInit) => {
        seen.push(init);
        return new Response("x");
      }) as typeof fetch,
    });
    const res = await api.request<Response>("POST", "/turns", { body: {}, stream: true });
    expect(await res.text()).toBe("x");
    expect(Object.keys(seen[0]!.headers as object)).not.toContain("Idempotency-Key");
  });
});
