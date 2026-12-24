// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// maturad's consent screen for agents (internal/api/consent.html), run as the browser runs it.
import { fireEvent, screen, waitFor } from "@testing-library/dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import page from "../../../../internal/api/consent.html?raw";

const apps = [
  { app: "agentcanvas", slug: "agentcanvas", name: "AgentCanvas", permissions: ["run.start", "workflow.read"] },
  { app: "notes-web", slug: "notes", name: "Notes", permissions: ["*", "workflow.read"] },
];
const agent = { client_id: "agent-1", kind: "agent", name: "Bot", description: null, owner: "Mia", consent: "required" };

/** Opens the page as it is after the sign-in, for a person whose consent so far is current. */
async function open(current: object | null) {
  const sent: unknown[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    if (url.endsWith("/token")) return Response.json({ access_token: "t" });
    if (url.startsWith("/v1/me/consent-request")) return Response.json({ agent, tenant_name: "Acme", apps, current });
    sent.push(JSON.parse(String(init?.body)));
    return Response.json({}, { status: 201 });
  });
  sessionStorage.setItem("matura.consent", JSON.stringify({ clientId: "agent-1", verifier: "v", state: "s" }));
  history.replaceState(null, "", "/agents/consent?code=c&state=s");
  document.body.innerHTML = page.slice(page.indexOf("<main>"), page.indexOf("<script"));
  const script = page.slice(page.indexOf(">", page.indexOf("<script")) + 1, page.indexOf("</script>"));
  new Function(script.replace("{{.Config}}", JSON.stringify({ issuer: "http://id.test/realms/m", client_id: "c" })))();
  await waitFor(() => expect(document.body.textContent).toContain("Allow Bot to act for you?"));
  return sent;
}

const box = (label: string) => screen.getByLabelText(label) as HTMLInputElement;
const ticked = () => (screen.getAllByRole("checkbox") as HTMLInputElement[]).map((b) => b.checked);
async function allow() {
  fireEvent.click(document.getElementById("allow")!);
  await waitFor(() => expect(document.getElementById("title")!.textContent).toBe("Allowed"));
}

beforeEach(() => sessionStorage.clear());
afterEach(() => vi.unstubAllGlobals());

describe("the consent screen", () => {
  it("announces what it says, and names the group of permissions", async () => {
    await open(null);
    expect(screen.getByRole("group", { name: "It will be able to do this for you" }).querySelectorAll("input")).toHaveLength(4);
    expect(document.title).toContain("Allow Bot to act for you?");
    await allow();
    expect(document.getElementById("title")!.closest('[role="status"]')).not.toBeNull();
    expect(document.title).toContain("Allowed");
  });

  it("sends what is ticked for each app", async () => {
    const sent = await open(null);
    expect(ticked()).toEqual([true, true, true, true]);
    fireEvent.click(box("workflow.read in AgentCanvas"));
    await allow();
    expect(sent).toEqual([{ client_id: "agent-1", apps: [
      { app: "agentcanvas", permissions: ["run.start"] }, { app: "notes", permissions: ["*", "workflow.read"] }] }]);
  });

  it("leaves out an app with nothing ticked, and allows everything when nothing is unticked", async () => {
    let sent = await open(null);
    fireEvent.click(box("everything you can do in Notes"));
    fireEvent.click(box("workflow.read in Notes"));
    await allow();
    expect(sent).toEqual([{ client_id: "agent-1", apps: [{ app: "agentcanvas", permissions: ["run.start", "workflow.read"] }] }]);
    sent = await open(null);
    await allow();
    expect(sent).toEqual([{ client_id: "agent-1" }]);
  });

  it("shows the consent given so far app by app, and one given for every app in each", async () => {
    await open({ id: "1", permissions: ["run.start", "workflow.read"], apps: [{ app: "agentcanvas", permissions: ["run.start"] }, { app: "notes", permissions: ["workflow.read"] }] });
    expect(ticked()).toEqual([true, false, false, true]);
    await open({ id: "1", permissions: ["workflow.read"] });
    expect(ticked()).toEqual([false, true, false, true]);
    await open({ id: "1", permissions: null });
    expect(ticked()).toEqual([true, true, true, true]);
  });
});
