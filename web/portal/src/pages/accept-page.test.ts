// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// maturad's invitation accept page (internal/api/accept.html), run as the browser runs it.
import { fireEvent, screen, waitFor } from "@testing-library/dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import ja from "../../../../internal/api/accept.ja.json";
import page from "../../../../internal/api/accept.html?raw";

const DEV_KEY = "matura.portal.dev"; // where the portal keeps the test user of development mode
const invitation = { tenant_name: "Acme", email: "mia@acme.test", state: "pending", expires_at: "2026-12-01T00:00:00Z" };

type Sent = { url: string; headers: Record<string, string>; body: unknown };

/** Opens the page from an invitation link, with the configuration maturad writes into it. */
function open(config: object, accept: { status: number; body: object } = { status: 200, body: { membership: { tenant_id: "t1" } } }) {
  const sent: Sent[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    if (url.startsWith("/invitations/preview")) return Response.json(invitation);
    sent.push({ url, headers: (init?.headers ?? {}) as Record<string, string>, body: JSON.parse(String(init?.body)) });
    return Response.json(accept.body, { status: accept.status });
  });
  history.replaceState(null, "", "/invitations/accept?token=tok");
  document.body.innerHTML = page.slice(page.indexOf("<main>"), page.indexOf("<script"));
  const script = page.slice(page.indexOf(">", page.indexOf("<script")) + 1, page.indexOf("</script>"));
  new Function(script.replace("{{.Config}}", JSON.stringify(config)).replace("{{.Texts}}", JSON.stringify({ ja })))();
  return sent;
}

const dev = { issuer: "http://id.test/realms/matura", client_id: "matura-console", dev: true };
const userId = () => screen.getByLabelText("User id") as HTMLInputElement;
const acceptButton = () => screen.getByRole("button", { name: "Accept as this test user" });
const shown = (text: string) => waitFor(() => expect(document.body.textContent).toContain(text));

beforeEach(() => sessionStorage.clear());
afterEach(() => vi.unstubAllGlobals());

describe("the accept page in development mode", () => {
  it("accepts as a test user with the invited address, and keeps that identity for the portal", async () => {
    const sent = open(dev);
    await shown("Join Acme");
    await shown("development mode");
    expect(document.getElementById("actions")!.hidden).toBe(true); // no sign-in, which could only end in a refusal
    const id = userId().value;
    expect(id).toMatch(/^[0-9a-f-]{36}$/);
    fireEvent.click(acceptButton());
    await shown("You're in");
    expect(sent).toEqual([{ url: "/v1/invitations:accept", body: { token: "tok" }, headers: { "Content-Type": "application/json", "X-Matura-Dev-User": id, "X-Matura-Dev-Email": "mia@acme.test" } }]);
    expect(JSON.parse(sessionStorage.getItem(DEV_KEY)!)).toEqual({ userId: id, email: "mia@acme.test", name: "", operator: false });
    expect(screen.getByRole("link", { name: "Open Acme" }).getAttribute("href")).toBe("/portal/t/t1");
  });

  it("starts from the test user already signed in with that address", async () => {
    const me = { userId: "11111111-1111-1111-1111-111111111111", email: "MIA@acme.test", name: "Mia", operator: true };
    sessionStorage.setItem(DEV_KEY, JSON.stringify(me));
    open(dev);
    await shown("Join Acme");
    expect(userId().value).toBe(me.userId);
    fireEvent.click(acceptButton());
    await shown("You're in");
    expect(JSON.parse(sessionStorage.getItem(DEV_KEY)!)).toEqual({ ...me, email: "mia@acme.test" });
  });

  it("asks for a UUID, and says why the server refused", async () => {
    const sent = open(dev, { status: 409, body: { detail: "conflict: app_user_email" } });
    await shown("Join Acme");
    fireEvent.input(userId(), { target: { value: "mia" } });
    fireEvent.click(acceptButton());
    await shown("must be a UUID");
    expect(sent).toEqual([]);
    fireEvent.input(userId(), { target: { value: "22222222-2222-2222-2222-222222222222" } });
    fireEvent.click(acceptButton());
    await shown("Not accepted: that address already belongs to another test user. Enter that user's id.");
    expect(sessionStorage.getItem(DEV_KEY)).toBeNull();
    acceptButton(); // the person can try another id
  });
});

describe("the accept page with sign-in", () => {
  it("offers Keycloak sign-in and no test user", async () => {
    const sent = open({ ...dev, dev: false });
    await shown("Join Acme");
    expect(document.getElementById("actions")!.hidden).toBe(false);
    expect(screen.queryByRole("button", { name: "Accept as this test user" })).toBeNull();
    expect(sent).toEqual([]);
  });
});

describe("the accept page after signing in", () => {
  /** Back from Keycloak with a code; the server refuses the acceptance with this problem. */
  function back(kind: string) {
    vi.stubGlobal("fetch", async (url: string) =>
      url.endsWith("/token") ? Response.json({ access_token: "t" }) : Response.json({ type: "urn:matura:problem:" + kind, detail: kind }, { status: 403 }),
    );
    sessionStorage.setItem("matura.invitation", JSON.stringify({ token: "tok", email: "mia@acme.test", tenant: "Acme", verifier: "v", state: "s" }));
    history.replaceState(null, "", "/invitations/accept?code=c&state=s");
    document.body.innerHTML = page.slice(page.indexOf("<main>"), page.indexOf("<script"));
    const script = page.slice(page.indexOf(">", page.indexOf("<script")) + 1, page.indexOf("</script>"));
    new Function(script.replace("{{.Config}}", JSON.stringify({ issuer: "http://id.test/realms/m", client_id: "c" })).replace("{{.Texts}}", "{}"))();
  }

  it.each([
    ["email-not-verified", "Verify your email first", true],
    ["wrong-invitee", "Wrong account", false],
    ["user-inactive", "This account is deactivated", true],
  ])("says what %s means, to a screen reader and in the tab too", async (kind, title, final) => {
    back(kind);
    await shown(title);
    expect(document.getElementById("actions")!.hidden).toBe(final); // signing in again helps with the wrong account only
    const live = screen.getByRole("status");
    expect(live.textContent).toContain(title);
    expect(live.contains(document.getElementById("message"))).toBe(true);
    expect(document.title).toContain(title);
  });
});

describe("the accept page in Japanese", () => {
  const both = { ...dev, languages: ["en", "ja"] };
  const browser = (...languages: string[]) => vi.spyOn(navigator, "languages", "get").mockReturnValue(languages);
  afterEach(() => {
    localStorage.clear();
    vi.restoreAllMocks();
  });

  it("follows the browser, with the names in their places", async () => {
    browser("fr", "ja-JP", "en");
    document.title = "Accept invitation · Acme ID";
    open(both);
    await shown("Acmeに参加");
    await shown("mia@acme.test宛てに招待が届いています。");
    expect(document.documentElement.lang).toBe("ja");
    expect(document.title).toBe("Acmeに参加 · Acme ID");
    fireEvent.click(screen.getByRole("button", { name: "このテストユーザーとして参加" }));
    await shown("参加しました");
  });

  it("follows the choice made in the portal before the browser", async () => {
    browser("ja");
    localStorage.setItem("matura.language", "en");
    open(both);
    await shown("Join Acme");
    expect(document.documentElement.lang).toBe("en");
  });

  it("is in English where the installation offers nothing else", async () => {
    browser("ja");
    localStorage.setItem("matura.language", "ja");
    open(dev);
    await shown("Join Acme");
  });
});
