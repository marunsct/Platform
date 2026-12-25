// SPDX-License-Identifier: Apache-2.0
import { ACME, BETA, ME, answers, sent, submitted, to, went } from "./backend.js";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { renderToString } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import {
  MaturaProvider, OrganisationSwitcher, SignInButton, SignOutButton, SignedIn, SignedOut, UserMenu,
} from "../src/index.js";

const show = (children: ReactNode) => render(<MaturaProvider>{children}</MaturaProvider>);
const signedOut = { status: 401, body: { error: "signed_out", sign_in_url: "/auth/sign-in" } };

describe("SignInButton", () => {
  it("is a link, with returnTo as an encoded value", () => {
    show(<><SignInButton /><SignInButton returnTo="/notes?a=1&step_up=1" organisation="@choose" className="big">Los</SignInButton></>);
    expect(screen.getByRole("link", { name: "Sign in" }).getAttribute("href")).toBe("/auth/sign-in");
    const own = screen.getByRole("link", { name: "Los" });
    expect(own.getAttribute("href")).toBe("/auth/sign-in?return_to=%2Fnotes%3Fa%3D1%26step_up%3D1&organisation=%40choose");
    expect(own.className).toBe("matura-sign-in big");
  });

  it("asks for what the backend said signing in needs", async () => {
    answers["GET /auth/me"] = { status: 401, body: { error: "step_up_required", sign_in_url: "/auth/sign-in?step_up=1&organisation=acme" } };
    show(<SignInButton returnTo="/notes" />);
    await waitFor(() => expect(screen.getByRole("link").getAttribute("href"))
      .toBe("/auth/sign-in?step_up=1&organisation=acme&return_to=%2Fnotes"));
  });
});

describe("SignOutButton", () => {
  it("is a form that posts, and works before any script runs", () => {
    const html = renderToString(<MaturaProvider><SignOutButton className="x">Ab</SignOutButton></MaturaProvider>);
    expect(html).toMatch(/<form[^>]* action="\/auth\/sign-out" method="post"[^>]*><button[^>]*class="matura-sign-out x"[^>]*>Ab<\/button><\/form>/);
  });

  it("opens the address of the answer, that of the realm too", async () => {
    const realm = "https://id.test/realms/matura/protocol/openid-connect/logout?client_id=notes";
    answers["POST /auth/sign-out"] = { body: { redirect: realm } };
    show(<SignOutButton />);
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(went).toEqual([realm]));
    expect(submitted).toEqual([]);
  });

  it("lets the browser post the form when the answer is a refusal or none", async () => {
    for (const answer of [{ status: 403, body: { error: "cross_site" } }, null]) {
      answers["POST /auth/sign-out"] = answer;
      submitted.length = 0;
      const { unmount } = show(<SignOutButton />);
      fireEvent.click(screen.getByRole("button"));
      await waitFor(() => expect(submitted).toEqual([{ action: "/auth/sign-out", method: "post", fields: {} }]));
      unmount();
    }
    expect(went).toEqual([]);
  });
});

describe("OrganisationSwitcher", () => {
  it("marks the current one, and switches only when asked to", async () => {
    answers["POST /auth/switch"] = { body: { organisation: BETA } };
    const { container } = show(<OrganisationSwitcher />);
    const select = await screen.findByRole<HTMLSelectElement>("combobox", { name: "Organisation" });
    expect(select.value).toBe("acme");
    expect([...select.options].map((o) => [o.text, o.value, o.disabled])).toEqual([
      ["Acme", "acme", false], ["Beta", "beta", false], ["Gone", "gone", true], ["Choose another…", "@choose", false],
    ]);
    const form = container.querySelector("form")!;
    expect([form.getAttribute("action"), form.method, form.className]).toEqual(["/auth/switch", "post", "matura-organisation-switcher"]);
    fireEvent.change(select, { target: { value: "beta" } });
    expect(to("/auth/switch")).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Switch organisation" }));
    await waitFor(() => expect(went).toEqual(["reload"]));
    expect(to("/auth/switch")[0]!.form).toEqual({ organisation: "beta", return_to: "/notes/5?tab=a%20b" });
  });

  it("shows the current one when the list has it not", async () => {
    answers["GET /auth/me"] = { body: { ...ME, organisation: { id: "x", slug: "zeta" } } };
    show(<OrganisationSwitcher />);
    expect((await screen.findByRole<HTMLSelectElement>("combobox")).value).toBe("zeta");
  });

  it("is one button to choose without a list", async () => {
    answers["GET /auth/organisations"] = { status: 404, body: { error: "not_found" } };
    answers["POST /auth/switch"] = { body: { redirect: "/auth/sign-in?organisation=%40choose" } };
    show(<OrganisationSwitcher returnTo="/home">Wechseln</OrganisationSwitcher>);
    fireEvent.click(await screen.findByRole("button", { name: "Wechseln" }));
    await waitFor(() => expect(went).toEqual(["/auth/sign-in?organisation=%40choose"]));
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(to("/auth/switch")[0]!.form).toEqual({ organisation: "@choose", return_to: "/home" });
  });

  it("lets the browser post the form after a refusal, so that the backend's page says why", async () => {
    answers["POST /auth/switch"] = { status: 403, body: { error: "not_a_member" } };
    show(<OrganisationSwitcher />);
    fireEvent.change(await screen.findByRole("combobox"), { target: { value: "beta" } });
    fireEvent.click(screen.getByRole("button"));
    await waitFor(() => expect(submitted).toEqual([
      { action: "/auth/switch", method: "post", fields: { organisation: "beta", return_to: "/notes/5?tab=a%20b" } },
    ]));
  });
});

describe("UserMenu", () => {
  it("shows the person, the organisation, the portal and sign-out", async () => {
    show(<UserMenu className="right"><a href="/settings">Settings</a></UserMenu>);
    const name = await screen.findByText("Ana");
    const menu = name.closest("details")!;
    expect(menu.className).toBe("matura-user-menu right");
    expect(menu.querySelector("summary")!.textContent).toBe("Ana");
    expect(menu.textContent).toContain("Signed in as ana@acme.test");
    expect(menu.textContent).toContain(ACME.slug);
    expect(screen.getByRole("link", { name: "Manage organisation", hidden: true }).getAttribute("href")).toBe("https://matura.test/portal/");
    expect(screen.getByRole("link", { name: "Settings", hidden: true })).not.toBeNull();
    expect(screen.getByRole("button", { name: "Sign out", hidden: true })).not.toBeNull();
  });

  it("does without a name and a portal, in the app's words", async () => {
    answers["GET /auth/me"] = { body: { ...ME, user: { ...ME.user, name: "" }, portal_url: null } };
    show(<UserMenu labels={{ signedInAs: "Angemeldet als {email}", signOut: "Abmelden", manage: "Verwalten" }} />);
    expect((await screen.findByText("ana@acme.test")).tagName).toBe("SUMMARY");
    expect(screen.getByText("Angemeldet als ana@acme.test")).not.toBeNull();
    expect(screen.queryByRole("link", { hidden: true })).toBeNull();
    expect(screen.getByRole("button", { name: "Abmelden", hidden: true })).not.toBeNull();
  });

  it("closes with Escape and with a press elsewhere", async () => {
    show(<><UserMenu><a href="/settings">Settings</a></UserMenu><p>elsewhere</p></>);
    const summary = await screen.findByText("Ana");
    const menu = summary.closest("details")!;
    const link = screen.getByRole("link", { name: "Settings", hidden: true });
    menu.open = true;
    fireEvent.pointerDown(link);
    fireEvent.keyDown(link, { key: "a" });
    expect(menu.open).toBe(true);
    link.focus();
    fireEvent.keyDown(link, { key: "Escape" });
    expect(menu.open).toBe(false);
    expect(document.activeElement).toBe(summary);
    menu.open = true;
    fireEvent.pointerDown(screen.getByText("elsewhere"));
    expect(menu.open).toBe(false);
  });

  it("is not there when signed out", async () => {
    answers["GET /auth/me"] = signedOut;
    const { container } = show(<><UserMenu /><OrganisationSwitcher /><SignedOut>out</SignedOut></>);
    await screen.findByText("out");
    expect(container.textContent).toBe("out");
  });
});

describe("SignedIn and SignedOut", () => {
  const both = <><SignedIn>in</SignedIn><SignedOut>out</SignedOut></>;

  it("show neither while loading, then one of them", async () => {
    const { container, unmount } = show(both);
    expect(container.textContent).toBe("");
    await waitFor(() => expect(container.textContent).toBe("in"));
    unmount();
    answers["GET /auth/me"] = signedOut;
    const out = show(both);
    await waitFor(() => expect(out.container.textContent).toBe("out"));
  });
});

describe("the browser's storage", () => {
  it("is touched by nothing", async () => {
    const touched = vi.fn(() => {
      throw new Error("a component used the browser's storage");
    });
    vi.spyOn(window, "localStorage", "get").mockImplementation(touched);
    vi.spyOn(window, "sessionStorage", "get").mockImplementation(touched);
    vi.spyOn(document, "cookie", "get").mockImplementation(touched);
    vi.spyOn(document, "cookie", "set").mockImplementation(touched);
    expect(() => window.localStorage).toThrow();
    expect(() => document.cookie).toThrow();
    touched.mockClear();

    answers["POST /auth/switch"] = { body: { organisation: BETA } };
    answers["POST /auth/sign-out"] = { body: { redirect: "/" } };
    show(<><SignInButton /><SignOutButton>Bye</SignOutButton><OrganisationSwitcher /><UserMenu /><SignedIn>in</SignedIn></>);
    fireEvent.click(await screen.findByRole("button", { name: "Switch organisation" }));
    fireEvent.click(screen.getByRole("button", { name: "Bye" }));
    await waitFor(() => expect([...went].sort()).toEqual(["/", "reload"]));
    expect(sent.length).toBeGreaterThan(3);
    expect(touched).not.toHaveBeenCalled();
  });
});
