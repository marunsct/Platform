// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The frame and a member's pages in Japanese: nothing on them is left in English but names, addresses and keys.
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { loadLanguage, LANGUAGE_KEY } from "../i18n";
import { JoinStart } from "../pages/Join";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";
import { render } from "@testing-library/react";

beforeAll(() => loadLanguage(["en", "ja"], null, ["ja-JP"]));
beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
});

/** Names of products and protocols, keys, and what the fake maturad's data holds. */
const NAMES = /Powered by Matura|https?:\/\/[\w./]+|notes\.test|Matura|API|Google|GitHub|English|Ctrl|Esc|Ann|Acme|Notes|Devflow|viewer|invoice\.send|script|abcd|acme|[\w.+-]+@[\w.-]+/g;

/** What is on the page in Latin letters, and in what a screen reader or a pointer is told. */
function english(): string[] {
  const said: string[] = [];
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  while (walker.nextNode()) said.push(walker.currentNode.textContent ?? "");
  for (const e of document.querySelectorAll("[aria-label], [title], [placeholder], [alt]")) for (const a of ["aria-label", "title", "placeholder", "alt"]) said.push(e.getAttribute(a) ?? "");
  return [...new Set(said.filter((s) => /[A-Za-z]{3}/.test(s.replace(NAMES, ""))))];
}

const org = { id: "t1", slug: "acme", name: "Acme", kind: "company", status: "active", plan: null, version: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" };
const request = {
  id: "a1", state: "pending", agent_name: "Ann", agent_kind: "agent", app_name: "Devflow", tenant_name: "Acme", permission: "invoice.send", summary: "Notes",
  created_at: new Date(Date.now() - 180_000).toISOString(), expires_at: new Date(Date.now() + 600_000).toISOString(), decided_at: null,
};
const member = (over: Routes = {}): Routes => ({
  ...signedIn("member"),
  "GET /v1/tenants/t1/members": { body: { items: [], count: 3 } },
  "GET /v1/tenants/t1/launcher": { body: { items: [{ app: "notes", name: "Notes", url: "https://notes.test/", roles: ["viewer"], state: "ready", launchable: true }, { app: "x", name: "Devflow", roles: [], state: "setting-up", launchable: false }] } },
  "GET /v1/portal/acme": { body: { organisation: { ...org, support_url: "mailto:help@acme.test" }, me: { id: "u1", name: "Ann", tenant_role: "member" }, portal: { mode: "builtin" }, links: {} } },
  "GET /v1/portal/acme/apps": { body: { items: [{ app: "notes", name: "Notes", url: "https://notes.test/", roles: ["viewer"], state: "ready" }] } },
  "GET /v1/me/approvals": { body: { items: [request, { ...request, id: "a2" }] } },
  "GET /v1/me/api-keys": { body: { items: [{ id: "k1", name: "script", app: "notes", app_name: "Notes", tenant_id: "t1", tenant_name: "Acme", prefix: "abcd", permissions: ["invoice.send"], created_at: "2026-01-01T00:00:00Z", expires_at: "2027-01-01T00:00:00Z", last_used_at: null }] } },
  "GET /v1/me/client-consents": { body: { items: [{ id: "c1", client_id: "https://notes.test/client.json", client_name: "Notes", client_host: "notes.test", tenant_name: "Acme", user_name: "Ann", app_name: "Devflow", permissions: ["invoice.send"], expires_at: "2027-01-01T00:00:00Z", last_used_at: null }] } },
  "GET /v1/me/mfa": { body: { configured: true, required: true, required_by: ["Acme"] } },
  "GET /v1/me/identities": {
    body: {
      password: true, passkeys: 2, can_link: true, organisation_sso: [{ organisation_id: "t1", organisation: "Acme" }],
      providers: [
        { alias: "google", name: "Google", enabled: true, linked: true, username: "ann@acme.test", since: "2026-10-02T00:00:00Z", can_unlink: true },
        { alias: "github", name: "GitHub", enabled: true, linked: false },
      ],
    },
  },
  ...over,
});
const config = { auth: "oidc" as const, issuer: "https://id.test/realms/m", client_id: "c", languages: ["en", "ja"] };
const heading = (name: string) => screen.findByRole("heading", { level: 1, name });

describe("in Japanese", () => {
  it.each([
    ["/o/acme", "利用できるアプリ", "Notesを開く"],
    ["/o/acme/account", "アカウント", "Googleとの連携を解除"],
    ["/organisations", "組織", "すべての組織"],
    ["/t/t1", "Acme", "メンバー"],
    ["/nowhere", "ページが見つかりません", "ポータルのホームに移動"],
  ])("%s", async (path, title, also) => {
    renderPortal(path, member(), {}, { config });
    await heading(title);
    await waitFor(() => expect(document.querySelector('main [aria-busy="true"]')).toBeNull());
    await waitFor(() => expect(document.body.innerHTML).toContain(also));
    expect(english()).toEqual([]);
  });

  it("a request, answered", async () => {
    renderPortal("/account?approval=a1", member({ "POST /v1/me/approvals/a1:refuse": { body: { ...request, state: "refused", decided_at: new Date().toISOString() } } }), {}, { config });
    const asked = await screen.findAllByText((_, e) => e?.tagName === "P" && e.textContent === "Ann（エージェント）が、AcmeのDevflowでinvoice.sendの権限を使おうとしています。");
    expect(asked).toHaveLength(2);
    expect(screen.getAllByText((_, e) => e?.tagName === "P" && /^3分前に依頼されました。あと\d+分で期限切れになります。$/.test(e.textContent ?? ""))).toHaveLength(2);
    expect(english()).toEqual([]);
    fireEvent.click(screen.getAllByRole("button", { name: "拒否" })[0]!);
    await screen.findByText("拒否しました。");
  });

  it("no organisation, an organisation that is not one's own, one that waits to be deleted", async () => {
    renderPortal("/", { ...member(), "GET /v1/me/tenants": { body: { items: [] } } });
    await heading("ようこそ");
    expect(english()).toEqual([]);
    document.body.innerHTML = "";
    renderPortal("/t/other", member());
    await screen.findByText("この組織のメンバーではありません");
    expect(english()).toEqual([]);
    document.body.innerHTML = "";
    renderPortal("/t/t1", { ...member(), "GET /v1/me/tenants": { body: { items: [{ ...org, status: "pending_deletion", purge_after: "2027-01-24T00:00:00Z", tenant_role: "owner" }] } } });
    await screen.findByText("Acmeは削除待ちです");
    expect(english()).toEqual([]);
  });

  it("the menus, the palette and the shortcuts", async () => {
    renderPortal("/t/t1", member());
    await heading("Acme");
    fireEvent.click(screen.getAllByRole("button", { name: /Ann/ })[0]!);
    await screen.findByRole("menuitem", { name: "サインアウト" });
    expect(english()).toEqual([]);
    fireEvent.click(screen.getByRole("menuitem", { name: "キーボードショートカット" }));
    await screen.findByText("「メンバー」に移動");
    expect(english()).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: /検索・移動/ }));
    const search = await screen.findByRole("combobox", { name: "ページや操作を検索" });
    expect(english()).toEqual([]);
    fireEvent.change(search, { target: { value: "roles" } }); // the English name finds a page too
    expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual([expect.stringContaining("ロール")]);
  });

  it("the page of a sign-up link, before signing in", async () => {
    const preview = { tenant_name: "Acme", allowed_email_domains: ["acme.test", "notes.test"], email_verification: "required", registration: true, social: ["google"] };
    sessionStorage.setItem("matura.portal.signup", "code");
    render(<JoinStart startSignIn={() => {}} doFetch={async () => Response.json(preview)} />);
    await heading("Acmeに参加");
    expect(document.querySelector("section > p")!.textContent).toBe(
      "Acmeのメンバーになります。acme.test、notes.testのメールアドレスをお持ちの方が対象です。新しいアカウントの場合は、先にメールアドレスの確認が必要です。",
    );
    screen.getByRole("button", { name: "Googleで続行" });
  });

  it("refusals", async () => {
    renderPortal("/t/t1/audit", member());
    await screen.findByText(/^この機能を利用できるのは、組織のオーナーと管理者だけです。/);
    document.body.innerHTML = "";
    renderPortal("/o/acme", member({ "GET /v1/portal/acme/apps": problem(429, "rate-limited", "slow down", { "Retry-After": "7" }) }));
    await screen.findByText("リクエストが多すぎます。7秒後にもう一度お試しください。");
  });
});

it("a person changes the language on My account, and the page starts again in it", async () => {
  const reload = vi.fn();
  vi.stubGlobal("location", { ...window.location, pathname: "/portal/account", reload });
  renderPortal("/account", member(), {}, { config });
  const choice = (await screen.findByLabelText("言語")) as HTMLSelectElement;
  expect([...choice.options].map((o) => o.text)).toEqual(["English", "日本語"]);
  expect(choice.value).toBe("ja");
  fireEvent.change(choice, { target: { value: "en" } });
  expect(localStorage.getItem(LANGUAGE_KEY)).toBe("en");
  expect(reload).toHaveBeenCalledOnce();
  vi.unstubAllGlobals();
});

it("an installation with one language offers no choice", async () => {
  renderPortal("/account", member());
  await screen.findByText("テーマ");
  expect(screen.queryByLabelText("言語")).toBeNull();
});
