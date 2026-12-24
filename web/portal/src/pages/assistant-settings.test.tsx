// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The assistant's pages: the installation's model configuration, the organisation's setting, and the audit log's mark.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Reply, type Routes } from "../test/harness";

const stored = {
  enabled: false,
  provider: "anthropic",
  base_url: "",
  model: "claude-opus-5-5",
  effort: "",
  max_output_tokens: 0,
  refusal_fallback: null,
  label: "Model: Claude, at Anthropic",
  level: "all",
  tenant_default: "",
  api_key_set: true,
  key_fingerprint: "ab12cd34",
  key_set_at: "2026-11-01T10:00:00Z",
  version: 4,
  status: "off",
  endpoint: "https://api.anthropic.com",
  model_is_local: false,
  usage_today: { turns: 12, tool_calls: 30, input_tokens: 4000, output_tokens: 900 },
  daily_token_budget: 0,
};

/** The operator's page with a server that records what it is sent. */
function operatorPage(more: Routes = {}, settings: object = stored) {
  const sent: { to: string; body: unknown }[] = [];
  const record =
    (to: string, reply: (body: Record<string, unknown>) => Reply) =>
    (body: unknown): Reply => {
      sent.push({ to, body });
      return reply(body as Record<string, unknown>);
    };
  const view = renderPortal("/operator/assistant", {
    ...signedIn(null, true),
    "GET /admin/v1/assistant": { body: settings },
    "PATCH /admin/v1/assistant": record("patch", (b) => ({ body: { ...settings, ...b, api_key: undefined, version: 5 } })),
    "POST /admin/v1/assistant:test": record("test", () => ({ body: { reachable: true, ok: true, tool_calling: false, latency_ns: 12_000_000, advice: "The model answered but did not call the test tool." } })),
    ...more,
  });
  return { ...view, sent };
}

const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } });
const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));

describe("the model configuration page", () => {
  it("says when the installation's configuration turns the assistant off", async () => {
    renderPortal("/operator/assistant", { ...signedIn(null, true), "GET /admin/v1/assistant": problem(404, "not-found", "not found") });
    await screen.findByText("Turned off in the installation's configuration");
    expect(screen.queryByRole("button", { name: "Turn on" })).toBeNull();
  });

  it("shows status, today's use and that a key is set, never a key", async () => {
    operatorPage();
    await screen.findByText(/Fingerprint/);
    expect(screen.getByText("ab12cd34")).toBeTruthy();
    expect(screen.queryByLabelText("API key", { selector: "input" })).toBeNull();
    const status = within(screen.getByRole("region", { name: "Status" }));
    expect(status.getByText("Off")).toBeTruthy();
    expect(status.getByText("4,900 tokens, no limit")).toBeTruthy();
    expect(status.getByText(/12 messages · 30 tool calls/)).toBeTruthy();
    expect(status.queryByRole("button", { name: "Turn off" })).toBeNull();
    click("Replace key");
    expect((screen.getByLabelText("API key", { selector: "input" }) as HTMLInputElement).value).toBe("");
    expect((screen.getByLabelText("Address") as HTMLInputElement).value).toBe("https://api.anthropic.com");
  });

  it("says that no daily budget is set, while the server warns of it", async () => {
    const line = "No daily token budget is set: usage is limited only by the plan.";
    const first = operatorPage({}, { ...stored, warnings: ["no daily budget is set"] });
    await screen.findByText(line);
    first.unmount();
    operatorPage({}, { ...stored, daily_token_budget: 1000, warnings: [] });
    await screen.findByText(/Fingerprint/);
    expect(screen.queryByText(line)).toBeNull();
  });

  it("shows why a configuration cannot be used", async () => {
    operatorPage({}, { ...stored, enabled: true, status: "error", last_error: "opening the assistant's API key failed" });
    await screen.findByText("Opening the assistant's API key failed.");
    expect(screen.getByRole("button", { name: "Turn off" })).toBeTruthy();
  });

  it("warns that the saved key goes with another provider, and turns on a local model", async () => {
    const { sent, qc } = operatorPage();
    await screen.findByText(/Fingerprint/);
    fireEvent.click(screen.getByRole("radio", { name: "Local model" }));
    expect(screen.getByText("The saved key will be removed unless you enter one.")).toBeTruthy();
    expect(screen.queryByLabelText("Effort")).toBeNull();
    click("Ollama in Compose");
    type("Model name", "llama3.1");
    type("Where answers come from", "Model: Llama, running here");
    click("Turn on");
    await screen.findByText("Assistant turned on");
    expect(sent).toEqual([
      {
        to: "patch",
        body: { provider: "openai-compatible", base_url: "http://ollama:11434/v1", model: "llama3.1", effort: "", label: "Model: Llama, running here", level: "all", tenant_default: "", enabled: true },
      },
    ]);
    expect(qc.getMutationCache().getAll()).toEqual([]);
  });

  it("sends a typed key once and forgets it", async () => {
    const { sent, qc } = operatorPage();
    await screen.findByText(/Fingerprint/);
    click("Replace key");
    type("API key", "sk-secret-value");
    click("Save without turning on");
    await screen.findByText("Assistant configuration saved");
    expect(sent[0]!.body).toMatchObject({ provider: "anthropic", base_url: "", api_key: "sk-secret-value" });
    await screen.findByText(/Fingerprint/);
    expect(document.body.innerHTML).not.toContain("sk-secret-value");
    expect(screen.queryByDisplayValue("sk-secret-value")).toBeNull();
    expect(JSON.stringify(qc.getQueryCache().getAll().map((q) => q.state.data))).not.toContain("sk-secret-value");
  });

  it("tests what the form holds and shows the advice", async () => {
    const { sent } = operatorPage();
    await screen.findByText(/Fingerprint/);
    type("Model name", "claude-other");
    click("Test connection");
    await screen.findByText("The model answered but did not call the test tool.");
    expect(screen.getByText("The model answers, but cannot use tools")).toBeTruthy();
    expect(sent).toEqual([{ to: "test", body: expect.objectContaining({ model: "claude-other" }) }]);
  });

  it("removes the key, turning off what cannot run without it", async () => {
    const { sent } = operatorPage({}, { ...stored, enabled: true, status: "on" });
    await screen.findByText(/Fingerprint/);
    click("Remove key");
    await screen.findByText("The assistant is turned off too, because this provider needs a key.");
    click("Remove");
    await screen.findByText("API key removed");
    expect(sent).toEqual([{ to: "patch", body: { remove_api_key: true, enabled: false } }]);
  });

  it("puts a refusal at its field", async () => {
    operatorPage({ "PATCH /admin/v1/assistant": { status: 400, body: { type: "urn:matura:problem:invalid-configuration", detail: "name the model, as the server calls it", field: "model" } } });
    await screen.findByText(/Fingerprint/);
    click("Turn on");
    await screen.findByText("Name the model, as the server calls it.");
    expect(screen.getByLabelText("Model name").getAttribute("aria-invalid")).toBe("true");
  });

  it("shows the current configuration when someone else changed it", async () => {
    let reads = 0;
    operatorPage({
      "GET /admin/v1/assistant": () => ({ body: reads++ ? { ...stored, model: "theirs", version: 9 } : stored }),
      "PATCH /admin/v1/assistant": problem(412, "version-mismatch", "the record changed"),
    });
    await screen.findByText(/Fingerprint/);
    type("Model name", "mine");
    click("Save without turning on");
    await screen.findByText(/Someone else changed this configuration/);
    expect((screen.getByLabelText("Model name") as HTMLInputElement).value).toBe("theirs");
  });

  const value = (label: string) => (screen.getByLabelText(label) as HTMLInputElement).value;

  it("prefills where answers come from, previews it, and leaves alone what the operator wrote", async () => {
    const { sent } = operatorPage({}, { ...stored, label: "" });
    await screen.findByText(/Fingerprint/);
    const preview = () => screen.getByRole("group", { name: "Preview" }).textContent;
    expect(value("Where answers come from")).toBe("Model: claude-opus-5-5, at Anthropic");
    expect(preview()).toContain("Model: claude-opus-5-5, at Anthropic· What is sent?");
    type("Model name", "claude-other");
    expect(value("Where answers come from")).toBe("Model: claude-other, at Anthropic");
    type("Address", "https://gateway.example.com/v1");
    expect(value("Where answers come from")).toBe("Model: claude-other, at gateway.example.com");
    fireEvent.click(screen.getByRole("radio", { name: "Local model" }));
    expect(value("Where answers come from")).toBe("");
    expect(screen.queryByRole("group", { name: "Preview" })).toBeNull();
    type("Model name", "llama3.1");
    type("Address", "https://models.example.com/v1");
    expect(value("Where answers come from")).toBe("Model: llama3.1, at models.example.com");
    click("Ollama in Compose");
    expect(value("Where answers come from")).toBe("Model: llama3.1, running on this installation");
    click("Turn on");
    await screen.findByText("Assistant turned on");
    expect(sent[0]!.body).toMatchObject({ label: "Model: llama3.1, running on this installation" });
    type("Where answers come from", "Our own words");
    type("Model name", "llama4");
    expect(value("Where answers come from")).toBe("Our own words");
    expect(preview()).toContain("Our own words");
  });

  it("has one primary button, named for whether the assistant is on", async () => {
    // a server that keeps what it is sent
    let now: object = stored;
    const sent: { body: unknown }[] = [];
    operatorPage({
      "PATCH /admin/v1/assistant": (body) => {
        sent.push({ body });
        now = { ...now, ...(body as object), version: 4 + sent.length };
        return { body: now };
      },
      "GET /admin/v1/assistant": () => ({ body: now }),
    });
    await screen.findByText(/Fingerprint/);
    const primary = () => screen.getAllByRole("button").filter((b) => b.className.split(" ").includes("bg-accent"));
    expect(primary().map((b) => b.textContent)).toEqual(["Turn on"]);
    // nothing unsaved: nothing else to press, and Enter in a field does not turn it on
    expect(screen.queryByRole("button", { name: "Save without turning on" })).toBeNull();
    fireEvent.submit(screen.getByLabelText("Model name").closest("form")!);
    expect(sent).toEqual([]);
    click("Turn on");
    await screen.findByText("Assistant turned on");
    expect(primary().map((b) => b.textContent)).toEqual(["Save changes"]);
    const save = screen.getByRole("button", { name: "Save changes" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    type("Model name", "claude-other");
    expect(save.disabled).toBe(false);
    type("Model name", "claude-opus-5-5");
    expect(save.disabled).toBe(true);
    fireEvent.click(screen.getByRole("radio", { name: "Also look things up in the organisation" }));
    fireEvent.click(within(screen.getByRole("group", { name: "For organisations that have not chosen" })).getByRole("radio", { name: "Off" }));
    fireEvent.click(save);
    await screen.findByText("Assistant configuration saved");
    expect(sent[1]!.body).toMatchObject({ level: "read", tenant_default: "off" });
    expect(sent[1]!.body).not.toHaveProperty("enabled");
    click("Turn off");
    await screen.findByText("Assistant turned off");
    expect(sent[2]!.body).toEqual({ enabled: false });
  });

  it("starts with an empty state where nothing is set up", async () => {
    operatorPage({}, { ...stored, provider: "", model: "", label: "", level: "", api_key_set: false, version: 0, endpoint: "" });
    await screen.findByText("The assistant is not set up");
    expect(screen.queryByText("Used today")).toBeNull();
    expect(screen.getByRole("button", { name: "Turn on" })).toBeTruthy();
  });

  it("words the effort and says a failed turn-off in the status card", async () => {
    operatorPage({ "PATCH /admin/v1/assistant": problem(500, "internal", "something broke") }, { ...stored, enabled: true, status: "on", daily_token_budget: 10000 });
    await screen.findByText(/Fingerprint/);
    expect([...(screen.getByLabelText("Effort") as HTMLSelectElement).options].map((o) => o.text)).toEqual(["Default", "None", "Low", "Medium", "High", "Extra high", "Maximum"]);
    expect(screen.getByText("4,900 of 10,000 tokens")).toBeTruthy();
    click("Turn off");
    const status = screen.getByRole("region", { name: "Status" });
    await within(status).findByRole("alert");
  });
});

describe("the organisation's assistant setting", () => {
  const organisation = (can_change: boolean) => ({ enabled: false, reason: "organisation", label: "Model: Llama", organisation: { setting: "default", can_change, month_tokens: 1200, month_token_limit: 5000 } });

  const radio = (name: string | RegExp) => screen.getByRole("radio", { name }) as HTMLInputElement;

  it("is turned on by an owner", async () => {
    const bodies: unknown[] = [];
    renderPortal("/t/t1/settings", {
      ...signedIn("owner"),
      "GET /v1/assistant": { body: organisation(true) },
      "PATCH /v1/tenants/t1": (body) => {
        bodies.push(body);
        return { body: { id: "t1", name: "Acme", version: 2 } };
      },
    });
    await screen.findByRole("group", { name: "Assistant in this organisation" });
    await waitFor(() => expect(radio("On").closest("fieldset")!.disabled).toBe(false));
    expect(screen.getByText("1,200 of 5,000 tokens")).toBeTruthy();
    expect(screen.getByText("What is never sent")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Open the assistant" })).toBeNull();
    fireEvent.click(radio("On"));
    await screen.findByText("Assistant setting saved");
    expect(bodies).toEqual([{ assistant: "on" }]);
  });

  it.each([
    [{ enabled: true, reason: undefined }, "Follow the installation (currently on)"],
    [{ enabled: false, reason: "organisation" }, "Follow the installation (currently off)"],
    [{ enabled: false, reason: "plan" }, "Follow the installation"],
  ])("names what the default resolves to where it is known: %o", async (state, name) => {
    renderPortal("/t/t1/settings", { ...signedIn("owner"), "GET /v1/assistant": { body: { ...organisation(true), ...state } } });
    expect(await screen.findByRole("radio", { name })).toBeTruthy();
  });

  it("says nothing of the default while the organisation has chosen, and offers to open the assistant", async () => {
    const chosen = { ...organisation(true), enabled: true, reason: undefined, organisation: { ...organisation(true).organisation, setting: "on" } };
    renderPortal("/t/t1/settings", { ...signedIn("owner"), "GET /v1/assistant": { body: chosen } });
    expect(await screen.findByRole("radio", { name: "Follow the installation" })).toBeTruthy();
    expect(radio("On").checked).toBe(true);
    expect(await screen.findByRole("button", { name: "Open the assistant" })).toBeTruthy();
  });

  it("is only shown to an admin", async () => {
    renderPortal("/t/t1/settings", { ...signedIn("admin"), "GET /v1/assistant": { body: organisation(false) } });
    await screen.findByText("(only owners change this)", { selector: "section[aria-label=Assistant] span" });
    expect(screen.queryByRole("group", { name: "Assistant in this organisation" })).toBeNull();
  });

  it("is not there where the installation has no assistant", async () => {
    const view = renderPortal("/t/t1/settings", { ...signedIn("owner"), "GET /v1/assistant": { body: { enabled: false, reason: "installation" } } });
    await screen.findByRole("heading", { level: 1, name: "Settings" });
    await waitFor(() => expect(view.calls).toContain("GET /v1/assistant?tenant=t1"));
    expect(screen.queryByRole("region", { name: "Assistant" })).toBeNull();
    expect(screen.queryByRole("link", { name: "Assistant" })).toBeNull();
  });
});

describe("the audit log", () => {
  const event = { id: 1, seq: 1, time: "2026-01-01T00:00:00Z", actor: { kind: "user", email: "ann@acme.test", via: { kind: "assistant" } }, action: "workspace.created", target: "workspace:w1", hash: "h", data: {} };

  it("marks changes made through the assistant and filters on them", async () => {
    const view = renderPortal("/t/t1/audit", { ...signedIn("owner"), "GET /v1/tenants/t1/audit": { body: { items: [event] } } });
    await screen.findByText("via assistant");
    fireEvent.change(screen.getByRole("combobox", { name: "Made through" }), { target: { value: "assistant" } });
    await waitFor(() => expect(view.calls.some((c) => c.includes("/audit?") && c.includes("via=assistant"))).toBe(true));
  });
});
