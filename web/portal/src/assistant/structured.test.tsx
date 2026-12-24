// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Structured input (docs/review/2026-11-30-assistant-ux.md 4.5 to 4.7, 12): questions, task forms, the confirmation
// card, next steps, the handoff card, and all of it again from History.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const BASE = "/v1/tenants/t1/assistant";
const C1 = `${BASE}/conversations/c1`;
const TURN = `POST ${C1}/turns`;
const on = { enabled: true, label: "Model: Llama", level: "all", turns_left_today: 150, max_message_chars: 8000 };
const conversation = { id: "c1", title: "Earlier", created_at: "2026-01-01T00:00:00Z", updated_at: new Date().toISOString(), expires_at: "2027-01-01T00:00:00Z" };
const sse = (...events: [string, unknown][]) => events.map(([type, data]) => `event: ${type}\ndata: ${JSON.stringify(data)}\n\n`).join("");
const done: [string, unknown] = ["done", { message_id: "m2", stop: "end" }];
const answered = { raw: sse(["text", { text: "Thank you." }], done) };

const routes = (more: Routes = {}): Routes => ({
  ...signedIn("owner"),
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
  const box = (await screen.findByRole("textbox", { name: "Message to the assistant" })) as HTMLTextAreaElement;
  return { ...view, box };
}
function type(box: HTMLElement, text: string) {
  fireEvent.change(box, { target: { value: text } });
  fireEvent.keyDown(box, { key: "Enter" });
}

const options = (n: number, id = "o") => Array.from({ length: n }, (_, i) => ({ value: `${id}${i + 1}`, label: `Option ${i + 1}` }));
const question = (header: string, more: Record<string, unknown> = {}) => ({ header, question: `Which ${header}?`, kind: "one", options: options(2), ...more });
const askEvent = (...questions: unknown[]): [string, unknown] => ["ask", { type: "ask", id: "q1", questions, question: "old", choices: ["old choice"] }];

/** Sends a first message, which is answered with the events; every turn's body is kept. */
async function asking(events: [string, unknown][], more: Routes = {}) {
  const sent: Record<string, unknown>[] = [];
  const view = await openPanel(
    routes({
      [TURN]: (body) => {
        sent.push(body as Record<string, unknown>);
        return sent.length > 1 ? answered : { raw: sse(...events, done) };
      },
      ...more,
    }),
  );
  type(view.box, "Start");
  return { ...view, sent };
}

const card = () => screen.findByRole("group", { name: "Question" });
const page = "/t/$tid/members";

beforeEach(() => localStorage.clear());
afterEach(() => vi.unstubAllGlobals());

describe("a question", () => {
  it("of a few choices is radios that answer at once, as an answer and never as a message", async () => {
    const q = question("Role", { options: [{ value: "member", label: "Member", description: "Uses the apps." }, { value: "u-7", label: "Mia" }] });
    const view = await asking([askEvent(q)]);
    const c = await card();
    expect(within(c).getAllByRole("radio")).toHaveLength(2);
    expect(within(c).queryByRole("button", { name: "Continue" })).toBeNull();
    expect(screen.queryByText("old choice")).toBeNull();
    fireEvent.click(within(c).getByRole("radio", { name: /Mia/ }));
    await screen.findByText("Thank you.");
    expect(view.sent[1]).toEqual({ answer: { ask_id: "q1", values: [["u-7"]], other: null }, page });
    // the bubble and the shrunk card name the label only
    expect(screen.getByText("Role: Mia")).toBeTruthy();
    expect(within(screen.getByRole("group", { name: "Question, answered" })).getByText("Role · Mia")).toBeTruthy();
    expect(screen.queryByRole("radio")).toBeNull();
    // an answer is not something to send again as text
    fireEvent.keyDown(view.box, { key: "ArrowUp" });
    expect(view.box.value).toBe("Start");
  });

  it("is not answered by passing over the choices with the arrows", async () => {
    const view = await asking([askEvent(question("Role"))]);
    const radios = within(await card()).getAllByRole("radio");
    fireEvent.keyDown(radios[0]!, { key: "ArrowDown" });
    fireEvent.click(radios[1]!);
    expect(view.sent).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByText("Thank you.");
    expect(view.sent[1]!.answer).toEqual({ ask_id: "q1", values: [["o2"]], other: null });
  });

  it("is chosen with a number key, and gets the focus when it arrives", async () => {
    const sent: Record<string, unknown>[] = [];
    const view = await openPanel(
      routes({
        [TURN]: (body) => {
          sent.push(body as Record<string, unknown>);
          return sent.length > 1 ? answered : { raw: sse(askEvent(question("Role")), done) };
        },
      }),
    );
    view.box.focus();
    type(view.box, "Start");
    const radios = within(await card()).getAllByRole("radio");
    await waitFor(() => expect(document.activeElement).toBe(radios[0]));
    fireEvent.keyDown(radios[0]!, { key: "2" });
    await screen.findByText("Thank you.");
    expect(sent[1]!.answer).toEqual({ ask_id: "q1", values: [["o2"]], other: null });
  });

  it.each([
    ["one", 6, 6, 0, 0],
    ["one", 8, 0, 0, 1],
    ["many", 3, 0, 3, 0],
    ["many", 8, 0, 0, 1],
  ])("of kind %s with %i options has its control and waits for Continue", async (kind, n, radios, boxes, combos) => {
    await asking([askEvent(question("Pick", { kind, options: options(n) }))]);
    const c = await card();
    expect(within(c).queryAllByRole("radio")).toHaveLength(radios);
    expect(within(c).queryAllByRole("checkbox")).toHaveLength(boxes);
    expect(within(c).queryAllByRole("combobox")).toHaveLength(combos);
    expect((within(c).getByRole("button", { name: "Continue" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("chooses several of many by searching, with a chip for each", async () => {
    const view = await asking([askEvent(question("Who", { kind: "many", options: options(9) }))]);
    const combo = within(await card()).getByRole("combobox");
    for (const name of ["Option 2", "Option 3", "Option 4"]) {
      fireEvent.click(combo);
      fireEvent.click(screen.getByRole("option", { name }));
    }
    fireEvent.click(screen.getByRole("button", { name: "Remove Option 3" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByText("Thank you.");
    expect(view.sent[1]!.answer).toEqual({ ask_id: "q1", values: [["o2", "o4"]], other: null });
  });

  it("finds a record beyond those it lists", async () => {
    const view = await asking([askEvent(question("Member", { source: "members", more: true, options: options(2, "u") }))], {
      [`GET ${C1}/options`]: { body: { items: [{ value: "u-zoe", label: "Zoe Last", description: "zoe@acme.test" }], more: false } },
    });
    fireEvent.change(within(await card()).getByRole("combobox"), { target: { value: "zoe" } });
    fireEvent.click(await screen.findByRole("option", { name: /Zoe Last/ }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByText("Thank you.");
    expect(view.sent[1]!.answer).toEqual({ ask_id: "q1", values: [["u-zoe"]], other: null });
    expect(screen.getByText("Member: Zoe Last")).toBeTruthy();
  });

  it("of several parts is answered with one Continue, and a refusal shows at its question", async () => {
    let n = 0;
    const sent: unknown[] = [];
    const view = await openPanel(
      routes({
        [TURN]: (body) => {
          sent.push(body);
          if (!n++) return { raw: sse(askEvent(question("Email", { kind: "text", format: "email", options: null }), question("Role")), done) };
          return n === 2 ? problem(422, "invalid", 'Email: "x@y" is not an email address') : answered;
        },
      }),
    );
    type(view.box, "Invite");
    const c = await card();
    const email = within(c).getByRole("textbox", { name: "Which Email?" }) as HTMLInputElement;
    expect(email.type).toBe("email");
    const go = within(c).getByRole("button", { name: "Continue" }) as HTMLButtonElement;
    fireEvent.change(email, { target: { value: " x@y " } });
    fireEvent.click(within(c).getByRole("radio", { name: "Option 1" }));
    expect(sent).toHaveLength(1);
    fireEvent.click(go);
    expect((await within(c).findByRole("alert")).textContent).toContain("is not an email address");
    // what was typed is still there, and the refusal belongs to its field
    const again = within(c).getByRole("textbox", { name: "Which Email?" }) as HTMLInputElement;
    expect(again.value).toBe("x@y");
    expect(again.getAttribute("aria-invalid")).toBe("true");
    fireEvent.click(within(c).getByRole("button", { name: "Continue" }));
    await screen.findByText("Thank you.");
    expect((sent[2] as { answer: unknown }).answer).toEqual({ ask_id: "q1", values: [["x@y"], ["o1"]], other: null });
  });

  it("takes an answer in the person's own words through the composer", async () => {
    const view = await asking([askEvent(question("Role"))]);
    fireEvent.click(within(await card()).getByRole("button", { name: "Something else…" }));
    expect(document.activeElement).toBe(view.box);
    type(view.box, "Neither of those");
    await screen.findByText("Thank you.");
    expect(view.sent[1]).toEqual({ answer: { ask_id: "q1", values: [[]], other: "Neither of those" }, page });
  });

  it("leaves a message typed without it a message", async () => {
    const view = await asking([askEvent(question("Role"))]);
    await card();
    type(view.box, "Something unrelated");
    await screen.findByText("Thank you.");
    expect(view.sent[1]).toEqual({ message: "Something unrelated", page });
  });

  it("tries a failed answer again with the same body", async () => {
    const sent: unknown[] = [];
    const view = await openPanel(
      routes({
        [TURN]: (body) => {
          sent.push(body);
          if (sent.length === 1) return { raw: sse(askEvent(question("Role")), done) };
          return sent.length === 2 ? problem(503, "assistant-unavailable", "the assistant is unavailable") : answered;
        },
      }),
    );
    type(view.box, "Start");
    fireEvent.click(within(await card()).getByRole("radio", { name: "Option 1" }));
    fireEvent.click(await screen.findByRole("button", { name: "Try again" }));
    await screen.findByText("Thank you.");
    expect(sent[2]).toEqual(sent[1]);
    expect(view.box.value).toBe("");
  });

  it("offers no way to try again when the server says it would not help", async () => {
    await asking([["error", { code: "assistant-unavailable", detail: "It will not work.", retry: false }]]);
    await screen.findByText("It will not work.");
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
  });
});

const action = (id: string, more: Record<string, unknown> = {}, card: Record<string, unknown> = {}) => ({
  id,
  turn_seq: 1,
  operation_id: "createInvitation",
  class: "change",
  state: "proposed",
  expires_at: new Date(Date.now() + 540_000).toISOString(),
  card: {
    title: "Invite ben@acme.test as admin",
    summary: "An invitation is sent by email.",
    operation_id: "createInvitation",
    class: "change",
    method: "POST",
    path: "/v1/tenants/t1/invitations",
    tainted: false,
    facts: [{ label: "Who", value: "ben@acme.test" }],
    action: "Send invitation",
    page: "/t/t1/invitations",
    page_title: "Invitations",
    ...card,
  },
  ...more,
});

const form = (more: Record<string, unknown> = {}) => ({
  type: "form",
  id: "f1",
  task: "invite_member",
  title: "Invite someone",
  state: "open",
  values: { tenant_role: "member" },
  suggested: [],
  steps: [
    {
      title: "Who",
      fields: [
        { name: "email", label: "Email address", kind: "email", required: true },
        { name: "tenant_role", label: "Organisation role", kind: "one", required: true, options: [{ value: "member", label: "Member" }, { value: "admin", label: "Admin" }] },
      ],
    },
    {
      title: "Access",
      fields: [
        { name: "app_roles", label: "Also give access to apps", kind: "pairs", then_label: "Role", options: [{ value: "notes", label: "Notes" }], options_by: { notes: [{ value: "editor", label: "editor" }] } },
        { name: "collections", label: "Collections", kind: "many", options: [] },
      ],
    },
  ],
  ...more,
});

describe("a task form", () => {
  it("opens from a task card, keeps its values across Back, becomes the review and back, and changes nothing until confirmed", async () => {
    const calls: [string, unknown][] = [];
    let n = 0;
    const keep = (name: string, reply: () => { status?: number; body: unknown }) => (body?: unknown) => {
      calls.push([name, body]);
      return reply();
    };
    const proposals = () => action(`a${n}`, {}, { form_id: "f1", task: "invite_member" });
    const view = await openPanel(
      routes({
        [`POST ${C1}/tasks`]: keep("start", () => ({ status: 201, body: form() })),
        [`POST ${C1}/tasks/f1:submit`]: keep("submit", () => (n++, { status: 201, body: { action: proposals(), form: form({ state: "proposed", action_id: `a${n}` }) } })),
        [`POST ${BASE}/actions/a1:cancel`]: keep("cancel", () => ({ body: { ...proposals(), state: "cancelled" } })),
        [`POST ${BASE}/actions/a2:confirm`]: keep("confirm", () => ({
          body: { action: { ...proposals(), state: "done" }, status: 201, body: {}, problem: null, next: [{ kind: "task", id: "invite_member", label: "Invite someone" }, { kind: "page", id: "/t/t1/apps", label: "Apps" }] },
        })),
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Invite someone" }));
    const f = () => screen.getByRole("group", { name: "Form: Invite someone" });
    await screen.findByRole("group", { name: "Form: Invite someone" });
    expect(calls).toEqual([["start", { task: "invite_member" }]]);
    const email = () => within(f()).getByRole("textbox", { name: "Email address" }) as HTMLInputElement;
    await waitFor(() => expect(document.activeElement).toBe(email()));
    expect(within(f()).getByText("1 Who").getAttribute("aria-current")).toBe("step");
    fireEvent.click(within(f()).getByRole("button", { name: "Continue" }));
    expect(within(f()).getByRole("alert").textContent).toBe("Fill this in.");
    fireEvent.change(email(), { target: { value: "ben@acme.test" } });
    fireEvent.click(within(f()).getByRole("radio", { name: "Admin" }));
    fireEvent.click(within(f()).getByRole("button", { name: "Continue" }));
    // an optional choice with nothing to choose is not shown
    expect(within(f()).queryByText("Collections")).toBeNull();
    fireEvent.click(within(f()).getByRole("button", { name: "Also give access to apps" }));
    fireEvent.change(within(f()).getByRole("combobox", { name: "Also give access to apps, 1" }), { target: { value: "notes" } });
    fireEvent.change(within(f()).getByRole("combobox", { name: "Role in Notes" }), { target: { value: "editor" } });
    fireEvent.click(within(f()).getByRole("button", { name: "Back" }));
    expect(email().value).toBe("ben@acme.test");
    fireEvent.click(within(f()).getByRole("button", { name: "Continue" }));
    fireEvent.click(within(f()).getByRole("button", { name: "Continue" }));
    const send = await screen.findByRole("button", { name: "Send invitation" });
    expect(within(f()).getByRole("group", { name: /^Proposed change/ })).toBeTruthy();
    expect(within(f()).getByText("expires in 9 min")).toBeTruthy();
    expect(within(f()).getByText("Who", { selector: "dt" })).toBeTruthy();
    expect(screen.queryByRole("textbox", { name: "Email address" })).toBeNull();
    const body = { values: { email: "ben@acme.test", tenant_role: "admin", app_roles: [{ value: "notes", then: "editor" }] } };
    expect(calls.slice(1)).toEqual([["submit", body]]);
    expect(send).toBeTruthy();
    fireEvent.click(within(f()).getByRole("button", { name: "Edit" }));
    await screen.findByRole("textbox", { name: "Email address" });
    expect(email().value).toBe("ben@acme.test");
    fireEvent.click(within(f()).getByRole("button", { name: "Continue" }));
    fireEvent.click(within(f()).getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("button", { name: "Send invitation" }));
    await screen.findByText("Done.");
    expect(calls.map((c) => c[0])).toEqual(["start", "submit", "cancel", "submit", "confirm"]);
    await waitFor(() => expect(document.activeElement?.hasAttribute("data-outcome")).toBe(true));
    expect(screen.getByRole("button", { name: "Open Invitations" })).toBeTruthy();
    const next = screen.getByRole("region", { name: "Next" });
    expect(within(next).getByRole("button", { name: "Do this: Invite someone" })).toBeTruthy();
    expect(view.calls.some((c) => c.includes("/turns"))).toBe(false);
    fireEvent.click(within(next).getByRole("button", { name: "Open Apps" }));
    await waitFor(() => expect(view.router.state.location.pathname).toMatch(/\/t\/t1\/apps$/));
  });

  it("filled in by the assistant is tagged, shows what the server refuses at its fields, and can be cancelled", async () => {
    const filled = form({ origin: "assistant", values: { email: "ben@acme.test", tenant_role: "admin" }, suggested: ["email", "tenant_role"], steps: [form().steps[0]] });
    const view = await asking([["form", filled]], {
      [`POST ${C1}/tasks/f1:submit`]: { status: 422, body: { type: "urn:matura:problem:invalid", detail: "that address is a member already", fields: { email: "That address is a member already." } } },
      [`POST ${C1}/tasks/f1:cancel`]: { body: { ...filled, state: "cancelled" } },
    });
    const f = await screen.findByRole("group", { name: "Form: Invite someone" });
    expect(within(f).getAllByText("Suggested")).toHaveLength(2);
    const email = within(f).getByRole("textbox", { name: "Email address" });
    fireEvent.change(email, { target: { value: "mia@acme.test" } });
    expect(within(f).getAllByText("Suggested")).toHaveLength(1);
    fireEvent.click(within(f).getByRole("button", { name: "Continue" }));
    await within(f).findByText("That address is a member already.");
    expect(email.getAttribute("aria-invalid")).toBe("true");
    expect((email as HTMLInputElement).value).toBe("mia@acme.test");
    fireEvent.click(within(f).getByRole("button", { name: "Cancel" }));
    await screen.findByText("Invite someone: Cancelled. Nothing was changed.");
    expect(view.calls.some((c) => c.includes(":confirm"))).toBe(false);
  });

  it("takes a choice's options from the choice it depends on, and says what was looked for", async () => {
    const grant = form({
      title: "Give access to an app",
      values: {},
      search: { member: "mia" },
      steps: [
        {
          title: "Access",
          fields: [
            { name: "member", label: "Person", kind: "one", required: true, options: [...options(8, "u"), { value: "u-mia", label: "Mia" }] },
            { name: "app", label: "App", kind: "one", required: true, options: [{ value: "notes", label: "Notes" }, { value: "wiki", label: "Wiki" }] },
            { name: "role", label: "Role", kind: "one", required: true, depends: "app", options_by: { notes: [{ value: "editor", label: "editor" }], wiki: [{ value: "reader", label: "reader" }] } },
          ],
        },
      ],
    });
    await asking([["form", grant]]);
    const f = await screen.findByRole("group", { name: "Form: Give access to an app" });
    expect(within(f).getByText("The assistant looked for “mia”.")).toBeTruthy();
    fireEvent.click(within(f).getByRole("combobox", { name: "Person" }));
    expect(screen.getAllByRole("option")[0]!.textContent).toContain("Mia");
    expect(within(f).getByText("Make the choice above first.")).toBeTruthy();
    fireEvent.click(within(f).getByRole("radio", { name: "Notes" }));
    fireEvent.click(within(f).getByRole("radio", { name: "editor" }));
    fireEvent.click(within(f).getByRole("radio", { name: "Wiki" }));
    expect(within(f).queryByRole("radio", { name: "editor" })).toBeNull();
    expect((within(f).getByRole("radio", { name: "reader" }) as HTMLInputElement).checked).toBe(false);
  });

  it("finds a record beyond those it lists, with what depends on it, and sends it", async () => {
    const grant = form({
      title: "Give access to an app",
      values: {},
      steps: [
        {
          title: "Access",
          fields: [
            { name: "user_id", label: "Member", kind: "one", required: true, options: options(9, "u"), source: "members", more: true },
            { name: "app", label: "App", kind: "one", required: true, options: options(9, "a"), source: "apps", more: true },
            { name: "role", label: "Role", kind: "one", required: true, depends: "app", source: "app_roles", options_by: {} },
          ],
        },
      ],
    });
    let submitted: unknown;
    let fails = true;
    const found: Record<string, unknown> = {};
    const view = await asking([["form", grant]], {
      [`GET ${C1}/options`]: () => {
        if (fails) return problem(403, "options-unavailable", "this list cannot be read");
        return { body: { items: [found.next], more: false } };
      },
      [`POST ${C1}/tasks/f1:submit`]: (body) => {
        submitted = body;
        return { status: 422, body: { type: "urn:matura:problem:invalid", detail: "no", fields: { role: "Not now." } } };
      },
    });
    const f = await screen.findByRole("group", { name: "Form: Give access to an app" });
    const typeInto = (name: string, text: string) => fireEvent.change(within(f).getByRole("combobox", { name }), { target: { value: text } });
    typeInto("Member", "Zoe");
    await screen.findByText("The list could not be searched. Type again to retry.");
    fails = false;
    found.next = { value: "u-zoe", label: "Zoe Last" };
    typeInto("Member", "Zoe L");
    fireEvent.click(await screen.findByRole("option", { name: "Zoe Last" }));
    expect(view.calls.at(-1)).toBe(`GET ${C1}/options?source=members&q=Zoe+L`);
    expect((within(f).getByRole("combobox", { name: "Member" }) as HTMLInputElement).value).toBe("Zoe Last");
    found.next = { value: "wiki", label: "Wiki" };
    typeInto("App", "wik");
    const wiki = await screen.findByRole("option", { name: "Wiki" });
    found.next = { value: "reader", label: "Reader" };
    fireEvent.click(wiki);
    fireEvent.click(await within(f).findByRole("radio", { name: "Reader" }));
    expect(view.calls.at(-1)).toBe(`GET ${C1}/options?source=app_roles&arg=wiki`);
    fireEvent.click(within(f).getByRole("button", { name: "Continue" }));
    await within(f).findByText("Not now.");
    expect(submitted).toEqual({ values: { user_id: "u-zoe", app: "wiki", role: "reader" } });
  });

  it("opens from a next step, and says why one could not be opened", async () => {
    const view = await asking([["next", { type: "next", id: "n1", items: [{ kind: "task", id: "grant_app_role", label: "Give access to an app" }] }]], {
      [`POST ${C1}/tasks`]: problem(409, "task-unavailable", "no app is enabled here"),
    });
    fireEvent.click(await screen.findByRole("button", { name: "Do this: Give access to an app" }));
    await screen.findByText("No app is enabled here.");
    expect(view.sent).toHaveLength(1);
  });
});

describe("a card", () => {
  it("proposes again by naming the proposal only", async () => {
    const view = await asking([["action", action("v1")]], {
      [`POST ${BASE}/actions/v1:confirm`]: { body: { action: { ...action("v1"), state: "failed", result_status: 412 }, status: 412, body: null, problem: { detail: "version mismatch" }, next: [] } },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Send invitation" }));
    await screen.findByText("Not done.");
    fireEvent.click(screen.getByRole("button", { name: "Propose it again" }));
    await screen.findByText("Thank you.");
    expect(view.sent[1]).toEqual({ repeat: { action_id: "v1" }, page });
  });
});

describe("a handoff", () => {
  it("says why, and opens the page with what it takes, never a secret", async () => {
    const view = await asking([
      ["handoff", { type: "handoff", id: "h1", kind: "page", page: "/t/t1/sso", label: "Single sign-on", why: "secret", prefill: true, fields: { name: "Company sign-in", discovery_url: "https://id.acme.test", tenant: "acme" } }],
    ]);
    const c = await screen.findByRole("group", { name: "Done on a page: Single sign-on" });
    expect(within(c).getByText("This needs a secret typed in, so it is done on the page, not here.")).toBeTruthy();
    expect(within(c).getByText("Filled in for you: Name, Issuer URL")).toBeTruthy();
    expect((within(c).getByRole("textbox", { name: "Tenant" }) as HTMLInputElement).value).toBe("acme");
    fireEvent.click(within(c).getByRole("button", { name: "Open Single sign-on" }));
    await waitFor(() => expect(view.router.state.location.pathname).toMatch(/\/t\/t1\/sso$/));
  });

  it("gives each value a copy button where the page takes none", async () => {
    await asking([["handoff", { type: "handoff", id: "h1", kind: "page", page: "/t/t1/scim", label: "Directory sync", why: "class", prefill: false, fields: { group: "Sales" } }]]);
    const c = await screen.findByRole("group", { name: "Done on a page: Directory sync" });
    expect(within(c).getByRole("button", { name: "Copy Group" })).toBeTruthy();
    expect(within(c).queryByText(/Filled in for you/)).toBeNull();
  });
});

describe("a conversation opened from History", () => {
  it("shows its questions, steps, forms with their cards, buttons and the last next steps again", async () => {
    const m = (seq: number, role: string, more: Record<string, unknown> = {}) => ({ id: `m${seq}`, seq, role, content: "", citations: [], ...more });
    const ask = { type: "ask", id: "m3", questions: [question("Member", { options: [{ value: "u-9", label: "Mia" }, { value: "u-8", label: "Ann" }] })] };
    const pending = { type: "ask", id: "m9", questions: [question("Role")] };
    const thread = {
      conversation,
      actions: [action("a1", { turn_seq: 6, state: "done" }, { form_id: "f1" })],
      messages: [
        m(1, "user", { content: "Give Mia access", origin: "typed" }),
        m(2, "assistant", { content: "Which one?", steps: [{ label: "List members", state: "done" }] }),
        m(3, "widget", { widget: ask }),
        m(4, "user", { content: "Member: Mia (u-9)", origin: "choice" }),
        m(5, "user", { content: "the one in sales", origin: "typed" }),
        m(6, "assistant", { content: "Here is the form." }),
        m(7, "widget", { widget: { ...form({ state: "proposed", action_id: "a1" }), id: "f1" } }),
        m(8, "widget", { widget: { type: "handoff", id: "m8", kind: "page", page: "/t/t1/sso", label: "Single sign-on" } }),
        m(9, "widget", { widget: pending }),
        m(10, "widget", { widget: { type: "next", id: "m10", items: [{ kind: "page", id: "/t/t1/apps", label: "Apps" }] } }),
      ],
    };
    await openPanel(routes({ [`GET ${BASE}/conversations`]: { body: { items: [conversation] } }, [`GET ${C1}`]: { body: thread } }));
    fireEvent.click(screen.getByRole("button", { name: "History" }));
    fireEvent.click(await screen.findByRole("button", { name: /^Earlier/ }));
    await screen.findByRole("button", { name: "Checked 1 thing" });
    // what was chosen and typed is one bubble, without ids
    expect(screen.getByText(/Member: Mia\s+the one in sales/).textContent).not.toContain("u-9");
    expect(within(screen.getByRole("group", { name: "Question, answered" })).getByText("Member · Mia")).toBeTruthy();
    expect(within(screen.getByRole("group", { name: "Question" })).getAllByRole("radio")).toHaveLength(2);
    const f = screen.getByRole("group", { name: "Form: Invite someone" });
    expect(within(f).getByText("Done.")).toBeTruthy();
    expect(screen.getAllByRole("group", { name: /^Proposed change/ })).toHaveLength(1);
    expect(screen.getByRole("button", { name: "Open Single sign-on" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Open Apps" })).toBeTruthy();
    // the last message was a choice and typing together: not offered to be sent again as text
    expect(screen.queryByRole("button", { name: "Ask again" })).toBeNull();
  });
});
