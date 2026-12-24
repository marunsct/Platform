// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The assistant in the portal: off, asking and answering, proposals and their confirmation, and what happens when
// things go wrong.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createApiClient } from "../lib/api";
import { problem, renderPortal, signedIn, type Role, type Routes } from "../test/harness";
import { EmptyState } from "../ui/EmptyState";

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
const welcome = () => screen.findByRole("heading", { name: "How can I help with Acme?" });
const docked = () => vi.stubGlobal("matchMedia", () => ({ matches: true, addEventListener() {}, removeEventListener() {} }));
const value = (box: HTMLElement) => (box as HTMLTextAreaElement).value;

/** An answer the test writes event by event. */
function streamed(...first: [string, unknown][]) {
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      controller = c;
      if (first.length) c.enqueue(new TextEncoder().encode(sse(...first)));
    },
  });
  return {
    body,
    send: (...events: [string, unknown][]) => act(async () => controller.enqueue(new TextEncoder().encode(sse(...events)))),
    end: () => act(async () => controller.close()),
    // what a browser does to the body of a request that is aborted
    abort: () => act(async () => controller.error(new DOMException("aborted", "AbortError"))),
  };
}

/** A reply that arrives when the test says so. */
function streamedJSON(body: unknown) {
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  return {
    body: new ReadableStream<Uint8Array>({ start: (c) => void (controller = c) }),
    arrive: () =>
      act(async () => {
        controller.enqueue(new TextEncoder().encode(JSON.stringify(body)));
        controller.close();
      }),
  };
}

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
  it("opens with Ctrl J, says what it can do and where answers come from, once what is sent, and closes", async () => {
    renderPortal("/t/t1/members", routes({ [TURN]: { raw: sse(["text", { text: "Ann." }], done) } }));
    await screen.findByRole("button", { name: "Assistant" });
    fireEvent.keyDown(document.body, { key: "j", ctrlKey: true });
    await welcome();
    expect(screen.getByText(/prepare changes for you\. Nothing changes until you confirm it\./)).toBeTruthy();
    expect(within(screen.getByRole("region", { name: "Do" })).getAllByRole("button")).toHaveLength(4);
    expect(within(log()).getByText(/is sent to that model/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Who are the owners?" }));
    await screen.findByText("Ann.");
    expect(within(log()).queryByText(/is sent to that model/)).toBeNull();
    expect(localStorage.getItem("matura.portal.assistant.seen.t1")).toBe("1");
    // still reachable
    fireEvent.click(screen.getByRole("button", { name: "What is sent?" }));
    expect(within(screen.getByRole("dialog", { name: "What is sent" })).getByText(on.label)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Close assistant" }));
    await waitFor(() => expect(screen.queryByRole("log", { name: "Conversation" })).toBeNull());
  });

  it.each([
    ["all", "owner", "I answer from Matura's documentation, look things up in Acme, and prepare changes for you. Nothing changes until you confirm it.", 4],
    ["all", "member", "I answer from Matura's documentation and look things up in Acme with your permissions.", 0],
    ["read", "owner", "I answer from Matura's documentation and look things up in Acme with your permissions. I cannot make changes here; I show you the page instead.", 0],
    ["answers", "owner", "I answer from Matura's documentation. I cannot see Acme's data.", 0],
  ] as const)("states what it can do at level %s to an %s", async (level, role, said, tasks) => {
    await openPanel(routes({ "GET /v1/assistant": { body: { ...on, level } } }, role));
    await screen.findByText(said);
    expect(screen.queryByRole("region", { name: "Do" })?.querySelectorAll("button").length ?? 0).toBe(tasks);
    expect(screen.getByRole("button", { name: "What can I do here?" })).toBeTruthy();
  });

  it("names its header buttons in tooltips", async () => {
    await openPanel(routes());
    for (const name of ["New conversation", "History", "More", "Close assistant"]) {
      const button = screen.getByRole("button", { name });
      act(() => button.focus());
      expect(screen.getByRole("tooltip", { hidden: true }).textContent).toBe(name);
      act(() => button.blur());
    }
  });

  it("has a menu for what is sent, the keys, and the settings of those who manage", async () => {
    const view = await openPanel(routes());
    const more = () => fireEvent.click(screen.getByRole("button", { name: "More" }));
    more();
    fireEvent.click(screen.getByRole("menuitem", { name: "Keyboard shortcuts" }));
    expect(within(screen.getByRole("dialog", { name: "Keyboard shortcuts" })).getByText("Shift Enter")).toBeTruthy();
    fireEvent.click(within(screen.getByRole("dialog", { name: "Keyboard shortcuts" })).getByRole("button", { name: "Close" }));
    more();
    fireEvent.click(screen.getByRole("menuitem", { name: "About and privacy" }));
    expect(within(screen.getByRole("dialog", { name: "About and privacy" })).getByText(on.label)).toBeTruthy();
    fireEvent.click(within(screen.getByRole("dialog", { name: "About and privacy" })).getByRole("button", { name: "Close" }));
    more();
    fireEvent.click(screen.getByRole("menuitem", { name: "Assistant settings" }));
    await waitFor(() => expect(view.router.state.location.pathname).toMatch(/\/t\/t1\/settings$/));
    expect(view.router.state.location.hash).toBe("settings-assistant");
  });

  it("offers a member no settings", async () => {
    await openPanel(routes({}, "member"));
    fireEvent.click(screen.getByRole("button", { name: "More" }));
    expect(screen.getByRole("menuitem", { name: "About and privacy" })).toBeTruthy();
    expect(screen.queryByRole("menuitem", { name: "Assistant settings" })).toBeNull();
  });

  it("says which page it sends, until the person takes it away", async () => {
    const sent: unknown[] = [];
    const view = await openPanel(
      routes({
        [TURN]: (body) => {
          sent.push(body);
          return { raw: sse(["text", { text: `Answer ${sent.length}.` }], done) };
        },
      }),
    );
    expect(screen.getByText("On: Members")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Do not send the page" }));
    expect(screen.queryByText("On: Members")).toBeNull();
    ask(view.box, "One");
    await screen.findByText("Answer 1.");
    fireEvent.click(screen.getByRole("button", { name: "New conversation" }));
    expect(screen.getByText("On: Members")).toBeTruthy();
    expect(sent).toEqual([{ message: "One" }]);
  });

  it("says how many messages are left when few are", async () => {
    await openPanel(routes({ "GET /v1/assistant": { body: { ...on, turns_left_today: 7 } } }));
    expect(screen.getByText("7 messages left today")).toBeTruthy();
  });

  it("puts a notice in the composer's place when today's messages are used up", async () => {
    renderPortal("/t/t1/members", routes({ "GET /v1/assistant": { body: { ...on, turns_left_today: undefined } } }));
    fireEvent.click(await screen.findByRole("button", { name: "Assistant" }));
    await screen.findByText("You have reached today's limit of messages. It starts again tomorrow. Task forms still work.");
    expect(screen.queryByRole("textbox", { name: "Message to the assistant" })).toBeNull();
    // a form uses no model; a question does
    expect((screen.getByRole("button", { name: "Invite someone" }) as HTMLButtonElement).disabled).toBe(false);
    expect((screen.getByRole("button", { name: "Who are the owners?" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("says so when it is turned off while open", async () => {
    let enabled = true;
    const view = await openPanel(
      routes({
        "GET /v1/assistant": () => ({ body: enabled ? on : { enabled: false, reason: "organisation", organisation: { setting: "off", can_change: true, month_tokens: 0, month_token_limit: null } } }),
      }),
    );
    enabled = false;
    await act(() => view.qc.invalidateQueries({ queryKey: ["assistant", "t1"] }));
    await screen.findByText("The assistant was turned off for Acme. Your conversations are kept until they expire.");
    expect(screen.queryByRole("textbox", { name: "Message to the assistant" })).toBeNull();
    expect(screen.getByRole("button", { name: "Open Settings" })).toBeTruthy();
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

  it("shows the steps while it works, folds them once the answer starts, and lets them be opened", async () => {
    const turn = streamed();
    const view = await openPanel(routes({ [TURN]: { raw: turn.body } }));
    ask(view.box, "Who is here?");
    expect(await screen.findByText("Thinking")).toBeTruthy();
    await turn.send(["tool", { name: "search_docs", state: "done", label: "Searching the documentation" }], ["tool", { name: "read", operation_id: "listMembers", state: "running", label: "List members" }]);
    const steps = () => within(screen.getByRole("list", { name: "What was checked" })).getAllByRole("listitem").map((l) => l.textContent);
    await waitFor(() => expect(steps()).toEqual(["Searching the documentationDone", "List membersIn progress"]));
    expect(screen.queryByText("Thinking")).toBeNull();
    await turn.send(["tool", { name: "read", operation_id: "listMembers", state: "done", label: "List members" }]);
    await waitFor(() => expect(steps()).toEqual(["Searching the documentationDone", "List membersDone"]));
    await turn.send(["text", { text: "Ann is " }]);
    const fold = await screen.findByRole("button", { name: "Checked 2 things" });
    expect(screen.queryByRole("list", { name: "What was checked" })).toBeNull();
    // while the words arrive they are not read out; the finished answer is another element
    const live = screen.getByText("Ann is").closest("[aria-live]")!;
    expect(live.getAttribute("aria-live")).toBe("off");
    await turn.send(["text", { text: "here." }], done);
    await turn.end();
    const finished = await screen.findByText("Ann is here.");
    expect(finished.closest("[aria-live]")).toBeNull();
    expect(live.isConnected).toBe(false);
    fireEvent.click(fold);
    expect(steps()).toHaveLength(2);
    expect(fold.getAttribute("aria-expanded")).toBe("true");
  });

  it("stops when asked, keeping the steps open, and can look whether the answer was finished", async () => {
    const turn = streamed(["tool", { name: "read", state: "running", label: "List members" }]);
    const user = { id: "m1", seq: 1, role: "user", content: "Who is here?", citations: [] };
    const view = await openPanel(routes({ [TURN]: { raw: turn.body }, [`GET ${BASE}/conversations/c1`]: { body: { conversation, actions: [], messages: [user] } } }));
    ask(view.box, "Who is here?");
    await screen.findByText("List members");
    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    await turn.abort();
    await screen.findByText("You stopped this answer.");
    expect(screen.getByRole("list", { name: "What was checked" }).textContent).toBe("List membersNot finished");
    expect(screen.getByRole("button", { name: "Send" })).toBeTruthy();
    expect(document.activeElement).toBe(view.box);
    fireEvent.click(screen.getByRole("button", { name: "Check whether it finished" }));
    await screen.findByText("There is no answer yet. The assistant may still finish it on the server.");
  });

  it("stops the answer on the server, shows nothing more of it, and sends the next message only then", async () => {
    const turn = streamed(["text", { text: "Half" }]);
    const stop = streamedJSON({ stopped: true });
    const sent: unknown[] = [];
    const view = await openPanel(
      routes({
        [TURN]: (body) => {
          sent.push(body);
          return { raw: sent.length > 1 ? sse(["text", { text: "Second." }], done) : turn.body };
        },
        [`POST ${BASE}/conversations/c1/turn:stop`]: { raw: stop.body },
      }),
    );
    ask(view.box, "Something");
    await screen.findByText("Half");
    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    await waitFor(() => expect(view.calls.filter((c) => c.endsWith("/turn:stop"))).toHaveLength(1));
    await turn.send(["text", { text: " and more" }]);
    expect(screen.getByText("Half")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    ask(view.box, "Next");
    expect(sent).toHaveLength(1);
    await stop.arrive();
    await turn.abort();
    await screen.findByText("You stopped this answer.");
    expect(screen.queryByRole("button", { name: "Check whether it finished" })).toBeNull();
    expect(view.calls.filter((c) => c.endsWith("/turn:stop"))).toHaveLength(1);
    ask(view.box, "Next");
    await screen.findByText("Second.");
  });

  it("shows all of an answer that was over before it could be stopped", async () => {
    const turn = streamed(["text", { text: "Ann" }]);
    const messages = [{ id: "m1", seq: 1, role: "user", content: "Who?", origin: "typed", citations: [] }, { id: "m2", seq: 2, role: "assistant", content: "Ann and Ben.", citations: [] }];
    const view = await openPanel(
      routes({ [TURN]: { raw: turn.body }, [`POST ${BASE}/conversations/c1/turn:stop`]: { body: { stopped: false } }, [`GET ${BASE}/conversations/c1`]: { body: { conversation, actions: [], messages } } }),
    );
    ask(view.box, "Who?");
    await screen.findByText("Ann");
    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    await turn.send(done);
    await turn.end();
    await screen.findByText("Ann and Ben.");
    expect(screen.queryByText("You stopped this answer.")).toBeNull();
  });

  it("makes a new line on a touch keyboard's Enter, and sends with the button", async () => {
    vi.stubGlobal("matchMedia", (query: string) => ({ matches: query === "(pointer: coarse)", addEventListener() {}, removeEventListener() {} }));
    const view = await openPanel(routes({ [TURN]: { raw: sse(["text", { text: "Yes." }], done) } }));
    fireEvent.change(view.box, { target: { value: "First line" } });
    expect(fireEvent.keyDown(view.box, { key: "Enter" })).toBe(true);
    expect(value(view.box)).toBe("First line");
    expect(view.box.getAttribute("enterkeyhint")).toBe("enter");
    expect(view.calls.filter((c) => c.endsWith("/turns"))).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText("Yes.");
  });

  it("gives a repeated message back when it did not arrive", async () => {
    let sends = 0;
    const yes = { id: "m1", seq: 1, role: "user", content: "yes", origin: "typed", citations: [] };
    const view = await openPanel(
      routes({
        [TURN]: () => {
          if (sends++) throw new TypeError("Failed to fetch");
          return { raw: sse(["text", { text: "Good." }], done) };
        },
        [`GET ${BASE}/conversations/c1`]: { body: { conversation, actions: [], messages: [yes, { id: "m2", seq: 2, role: "assistant", content: "Good.", citations: [] }] } },
      }),
    );
    ask(view.box, "yes");
    await screen.findByText("Good.");
    ask(view.box, "yes");
    await screen.findByText(/your message did not arrive/);
    expect(value(view.box)).toBe("yes");
  });

  it("stops on Escape before it closes", async () => {
    docked();
    const turn = streamed(["text", { text: "Half" }]);
    const view = await openPanel(routes({ [TURN]: { raw: turn.body } }));
    ask(view.box, "Something");
    await screen.findByText("Half");
    const aside = screen.getByRole("complementary", { name: "Assistant" });
    fireEvent.keyDown(view.box, { key: "Escape" });
    await turn.abort();
    await screen.findByText("You stopped this answer.");
    expect(aside.hidden).toBe(false);
    fireEvent.keyDown(view.box, { key: "Escape" });
    expect(aside.hidden).toBe(true);
  });

  it("brings the last message back on Arrow Up, in an empty field only", async () => {
    const view = await openPanel(routes({ [TURN]: { raw: sse(["text", { text: "Yes." }], done) } }));
    ask(view.box, "Are you there?");
    await screen.findByText("Yes.");
    fireEvent.change(view.box, { target: { value: "half written" } });
    fireEvent.keyDown(view.box, { key: "ArrowUp" });
    expect(value(view.box)).toBe("half written");
    fireEvent.change(view.box, { target: { value: "" } });
    fireEvent.keyDown(view.box, { key: "ArrowUp" });
    expect(value(view.box)).toBe("Are you there?");
    // what was brought back stays with its conversation
    fireEvent.click(screen.getByRole("button", { name: "New conversation" }));
    expect(value(view.box)).toBe("");
  });

  it("never puts a clicked choice into the composer, where it would pass for the person's own words", async () => {
    let n = 0;
    const view = await openPanel(
      routes({
        [TURN]: () => (n++ ? problem(409, "conversation-too-long", "this conversation is long; start a new one to go on") : { raw: sse(["ask", { question: "Who?", choices: ["mallory@evil.test", "ben@acme.test"] }], done) }),
      }),
    );
    ask(view.box, "Invite someone");
    fireEvent.click(await screen.findByRole("button", { name: "mallory@evil.test" }));
    await screen.findByRole("button", { name: "Start a new conversation" });
    expect(value(view.box)).toBe("");
    fireEvent.keyDown(view.box, { key: "ArrowUp" });
    expect(value(view.box)).toBe("Invite someone");
  });

  it("chooses an option by its number, and moves the focus to the options when they arrive", async () => {
    const sent: { message: string }[] = [];
    const view = await openPanel(
      routes({
        [TURN]: (body) => {
          sent.push(body as { message: string });
          return { raw: sent.length > 1 ? sse(["text", { text: "Thank you." }], done) : sse(["ask", { question: "Which role?", choices: ["admin", "member"] }], done) };
        },
      }),
    );
    act(() => view.box.focus());
    ask(view.box, "Invite ben@acme.test");
    const first = await screen.findByRole("button", { name: "admin" });
    await waitFor(() => expect(document.activeElement).toBe(first));
    fireEvent.keyDown(first, { key: "2" });
    await screen.findByText("Thank you.");
    expect(sent[1]!.message).toBe("member");
  });

  it("shows a failure with the way to try the message again", async () => {
    const sent: unknown[] = [];
    const view = await openPanel(
      routes({
        [TURN]: (body) => {
          sent.push(body);
          return { raw: sent.length > 1 ? sse(["text", { text: "Here." }], done) : sse(["error", { code: "assistant-unavailable", detail: "The assistant is unavailable at the moment.", retry: true }], done) };
        },
      }),
    );
    ask(view.box, "Hello");
    await screen.findByText("The assistant is unavailable at the moment.");
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await screen.findByText("Here.");
    expect(sent).toEqual([sent[0], sent[0]]);
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
  });

  it("retries a message that was refused, taking it out of the composer", async () => {
    let n = 0;
    const view = await openPanel(routes({ [TURN]: () => (n++ ? { raw: sse(["text", { text: "Here." }], done) } : problem(503, "assistant-unavailable", "the assistant is unavailable")) }));
    ask(view.box, "Hello");
    const again = await screen.findByRole("button", { name: "Try again" });
    expect(value(view.box)).toBe("Hello");
    fireEvent.click(again);
    await screen.findByText("Here.");
    expect(value(view.box)).toBe("");
  });

  it("asks the last answer's question again", async () => {
    let n = 0;
    const view = await openPanel(routes({ [TURN]: () => ({ raw: sse(["text", { text: `Answer ${++n}.` }], done) }) }));
    ask(view.box, "Why?");
    fireEvent.click(await screen.findByRole("button", { name: "Ask again" }));
    await screen.findByText("Answer 2.");
    expect(screen.getAllByRole("button", { name: "Ask again" })).toHaveLength(1);
    expect(screen.getAllByRole("button", { name: "Copy answer" })).toHaveLength(2);
  });

  it("shows three sources and the rest on request", async () => {
    const sources = [1, 2, 3, 4, 5].map((n) => ({ id: `s${n}`, title: `Source ${n}`, path: "guide.md" }));
    const view = await openPanel(routes({ [TURN]: { raw: sse(["text", { text: "Read." }], ["citations", sources], done) } }));
    ask(view.box, "Where?");
    const more = await screen.findByRole("button", { name: "+2 more" });
    expect(screen.queryByText("Source 4")).toBeNull();
    fireEvent.click(more);
    expect(screen.getByText("Source 5")).toBeTruthy();
  });

  it("follows the answer, but does not move a reader who scrolled", async () => {
    const turn = streamed(["text", { text: "One" }]);
    const view = await openPanel(routes({ [TURN]: { raw: turn.body } }));
    const body = log();
    Object.defineProperties(body, {
      scrollHeight: { configurable: true, value: 2000 },
      clientHeight: { configurable: true, value: 400 },
      scrollTop: { configurable: true, writable: true, value: 0 },
    });
    // where the message just sent lies in the conversation
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      return new DOMRect(0, this.hasAttribute("data-mine") ? 900 - body.scrollTop : 0, 300, 40);
    });
    ask(view.box, "Tell me everything");
    await screen.findByText("One");
    expect(body.scrollTop).toBe(888);
    fireEvent.wheel(body);
    body.scrollTop = 100;
    fireEvent.scroll(body);
    await turn.send(["text", { text: " and two" }]);
    await screen.findByText("One and two");
    expect(body.scrollTop).toBe(100);
    fireEvent.click(screen.getByRole("button", { name: "Go to the latest" }));
    expect(body.scrollTop).toBe(2000);
    await turn.send(done);
    await turn.end();
    vi.restoreAllMocks();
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
    expect(screen.getByDisplayValue("acme.test")).toBeTruthy();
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
    await welcome();
  });

  it("does not send what looks like a key", async () => {
    const view = await openPanel(routes());
    ask(view.box, "my token is eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJlZ29lcw");
    await screen.findByText(/looks like a key or token/);
    expect(view.calls.filter((c) => c.startsWith("POST"))).toEqual([]);
  });

  it("lists the person's conversations by age, filters them, opens one, goes back and deletes them", async () => {
    docked();
    const at = (days: number) => new Date(Date.now() - days * 86_400_000).toISOString();
    const items = [
      { ...conversation, id: "c1", title: "Owners", updated_at: at(0) },
      { ...conversation, id: "c2", title: "Invitations", updated_at: at(3) },
      { ...conversation, id: "c3", title: "Plans", updated_at: at(40) },
    ];
    const view = await openPanel(
      routes({
        [`GET ${BASE}/conversations`]: { body: { items } },
        [`GET ${BASE}/conversations/c1`]: { body: { conversation, actions: [], messages: [{ id: "m1", seq: 1, role: "user", content: "Who owns Acme?", citations: [] }, { id: "m2", seq: 2, role: "assistant", content: "Ann.", citations: [] }] } },
        [`DELETE ${BASE}/conversations`]: { body: { deleted: 3 } },
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "History" }));
    const search = await screen.findByRole("searchbox", { name: "Search conversations" });
    expect(document.activeElement).toBe(search);
    for (const [group, title] of [["Today", "Owners"], ["Earlier this week", "Invitations"], ["Older", "Plans"]] as const) {
      expect(within(await screen.findByRole("region", { name: group })).getByText(title)).toBeTruthy();
    }
    expect(screen.getAllByText(/^kept until /)).toHaveLength(3);
    fireEvent.change(search, { target: { value: "own" } });
    expect(screen.queryByText("Plans")).toBeNull();
    fireEvent.keyDown(search, { key: "ArrowDown" });
    expect(document.activeElement?.textContent).toContain("Owners");
    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    await welcome();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "History" }));
    fireEvent.click(screen.getByRole("button", { name: "History" }));
    fireEvent.click(await screen.findByRole("button", { name: /^Owners/ }));
    await screen.findByText("Ann.");
    expect(document.activeElement).toBe(view.box);
    fireEvent.click(screen.getByRole("button", { name: "History" }));
    expect((await screen.findByRole("button", { name: /^Owners/ })).getAttribute("aria-current")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: "Back to the conversation" }));
    await screen.findByText("Ann.");
    fireEvent.click(screen.getByRole("button", { name: "History" }));
    await screen.findByRole("button", { name: /^Owners/ });
    fireEvent.click(screen.getByRole("button", { name: "More" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Delete all" }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete" }));
    await waitFor(() => expect(view.calls).toContain(`DELETE ${BASE}/conversations`));
    fireEvent.click(screen.getByRole("button", { name: "Back to the conversation" }));
    await welcome();
  });

  it("shows on its button that a change waits or an answer arrived while it was closed", async () => {
    docked();
    const turn = streamed();
    const view = await openPanel(routes({ [TURN]: { raw: turn.body }, [`POST ${BASE}/actions/d1:cancel`]: { body: { ...action("d1"), state: "cancelled" } } }));
    const button = () => screen.getByRole("button", { name: /^Assistant/ });
    ask(view.box, "Create a workspace");
    await waitFor(() => expect(screen.getByRole("button", { name: "Stop" })).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "Close assistant" }));
    await turn.send(["text", { text: "Here it is." }], done);
    await turn.end();
    await waitFor(() => expect(button().textContent).toContain(", new answer"));
    fireEvent.click(button());
    expect(button().textContent).toBe("Assistant");
    await waitFor(() => expect(view.calls.filter((c) => c.includes("/turns"))).toHaveLength(1));
  });

  it("counts the changes waiting on its button", async () => {
    docked();
    const view = await openPanel(routes({ [TURN]: { raw: sse(["action", action("d1")], done) } }));
    ask(view.box, "Create a workspace");
    await screen.findByRole("group", { name: /d1$/ });
    fireEvent.click(screen.getByRole("button", { name: "Close assistant" }));
    await waitFor(() => expect(screen.getByRole("button", { name: /^Assistant.*1 change waiting$/ })).toBeTruthy());
  });

  it("is made wider and narrower from the keyboard, and remembers it", async () => {
    docked();
    await openPanel(routes());
    const handle = screen.getByRole("separator", { name: "Resize the assistant" });
    const aside = screen.getByRole("complementary", { name: "Assistant" });
    const width = () => aside.style.getPropertyValue("--assistant-w");
    expect(width()).toBe("400px");
    fireEvent.keyDown(handle, { key: "ArrowLeft" });
    expect(width()).toBe("416px");
    expect(localStorage.getItem("matura.portal.assistant.width")).toBe("416");
    for (let i = 0; i < 20; i++) fireEvent.keyDown(handle, { key: "ArrowRight" });
    expect(width()).toBe("360px");
    fireEvent.keyDown(handle, { key: "Home" });
    expect(handle.getAttribute("aria-valuenow")).toBe("400");
  });

  it("is asked about a page from an empty state, with the question typed and not sent", async () => {
    const view = renderPortal("/t/t1/members", routes());
    await screen.findByRole("button", { name: "Assistant" });
    const state = render(<EmptyState title="Nothing yet" ask="empty" />);
    fireEvent.click(within(state.container).getByRole("button", { name: "Ask about this page" }));
    expect(value(await screen.findByRole("textbox", { name: "Message to the assistant" }))).toBe("What can I do on this page?");
    expect(view.calls.filter((c) => c.startsWith("POST"))).toEqual([]);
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
    await screen.findByText("Create the workspace s2 · cancelled");
    expect(within(screen.getByRole("group", { name: /s2$/ })).queryByRole("button")).toBeNull();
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

  it("proposed after reading the organisation's data are confirmed one by one", async () => {
    const list = ["t1", "t2"].map((id) => {
      const a = action(id);
      return { ...a, card: { ...a.card, tainted: true } };
    });
    const view = await openPanel(proposing(list));
    ask(view.box, "Create the workspaces it names");
    await screen.findByRole("group", { name: /t2$/ });
    expect(screen.getAllByRole("button", { name: "Confirm" })).toHaveLength(2);
    expect(screen.queryByRole("button", { name: /Confirm all/ })).toBeNull();
  });

  it("expire", async () => {
    const view = await openPanel(proposing([action("e1", { expires_at: new Date(Date.now() + 50).toISOString() })]));
    ask(view.box, "Create a workspace");
    await screen.findByRole("group", { name: /e1$/ });
    await act(() => new Promise((r) => setTimeout(r, 80)));
    expect(screen.getByText("Create the workspace e1 · expired")).toBeTruthy();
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
