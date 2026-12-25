// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";

/** The module as a page load finds it. */
const fresh = () => import("./i18n");
beforeEach(() => {
  vi.resetModules();
  document.documentElement.lang = "en";
});

describe("the language", () => {
  const chosen = async (offered: string[] | undefined, stored: string | null, wanted: string[]) => {
    vi.resetModules();
    const i18n = await fresh();
    await i18n.loadLanguage(offered, stored, wanted);
    return i18n.language;
  };

  it("is the person's choice, else the first the browser asks for, else the installation's first", async () => {
    expect(await chosen(["en", "ja"], "ja", ["en"])).toBe("ja");
    expect(await chosen(["en", "ja"], "en", ["ja"])).toBe("en");
    expect(await chosen(["en", "ja"], null, ["fr", "ja-JP", "en"])).toBe("ja");
    expect(await chosen(["en", "ja"], null, ["en-GB", "ja"])).toBe("en");
    expect(await chosen(["ja", "en"], null, ["fr"])).toBe("ja");
    expect(await chosen(["en", "ja"], null, [])).toBe("en");
  });

  it("is only ever one that is offered", async () => {
    expect(await chosen(["en", "ja"], "../../evil", ["fr"])).toBe("en");
    expect(await chosen(["ja"], "en", ["en"])).toBe("ja");
    expect(await chosen(undefined, "ja", ["ja"])).toBe("en");
  });

  it("is the page's, for screen readers and fonts, and that of its dates", async () => {
    const i18n = await fresh();
    expect(i18n.locale).toBeUndefined(); // one language: dates follow the browser
    await i18n.loadLanguage(["en", "ja"], null, ["ja-JP"]);
    expect(document.documentElement.lang).toBe("ja");
    expect(i18n.locale).toBe("ja-JP");
    const { formatDate } = await import("./app/states");
    expect(formatDate("2026-12-25T03:00:00Z")).toBe("2026年12月25日");
  });

  it("reaches the sign-in pages", async () => {
    const i18n = await fresh();
    await i18n.loadLanguage(["en", "ja"], null, ["ja"]);
    const { OidcAuth } = await import("./lib/auth");
    const navigate = vi.fn<(url: string) => void>();
    const fetch = async () => Response.json({ authorization_endpoint: "https://id.test/auth", token_endpoint: "https://id.test/token" });
    const auth = new OidcAuth(
      { auth: "oidc", issuer: "https://id.test", client_id: "c", languages: ["en", "ja"] },
      { fetch: fetch as unknown as typeof globalThis.fetch, storage: sessionStorage, navigate, origin: "http://m.test", basePath: "/portal" },
    );
    await auth.login("/portal/").catch(() => {});
    expect(new URL(navigate.mock.calls[0]![0]).searchParams.get("ui_locales")).toBe("ja");
  });
});

describe("a text", () => {
  it("is its English without a catalogue, with the values in their places", async () => {
    const { t, space } = await fresh();
    expect(t("Members")).toBe("Members");
    expect(t("Open {app}", { app: "Notes" }) + space + t("Try again.")).toBe("Open Notes Try again.");
  });

  it("is Japanese where there is one, and the English where there is not", async () => {
    const { loadLanguage, t } = await fresh();
    await loadLanguage(["en", "ja"], null, ["ja"]);
    expect(t("Members")).toBe("メンバー");
    expect(t("A page nobody has translated")).toBe("A page nobody has translated");
  });

  it("takes a value as it is: neither looked up nor filled in itself", async () => {
    const { loadLanguage, t } = await fresh();
    await loadLanguage(["en", "ja"], null, ["ja"]);
    expect(t("Open {app}", { app: "Members" })).toBe("Membersを開く");
    expect(t("Join {organisation} as {email}?", { organisation: "{email}", email: "ann@acme.test" })).toBe("ann@acme.testとして{email}に参加しますか？");
  });
});

it("a sentence with elements in it puts them where the language has them", async () => {
  const { parts } = await import("./i18nParts");
  const { renderToStaticMarkup } = await import("react-dom/server");
  const { createElement } = await import("react");
  const html = renderToStaticMarkup(createElement("p", null, ...parts("{app}で{permission}を使う", { permission: createElement("b", null, "<i>"), app: "Notes" })));
  expect(html).toBe("<p>Notesで<b>&lt;i&gt;</b>を使う</p>");
});
