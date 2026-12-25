// SPDX-License-Identifier: Apache-2.0
// The components against the sign-in kit itself (@matura/sdk/signin): what one sends is what the other reads.
import { submitted, went } from "./backend.js";
import { act, fireEvent, render, renderHook, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, expect, it, vi } from "vitest";
import { createSignIn } from "../../typescript/src/signin/index.js";
import { APP, BETA, Browser, OWN, Realm, app } from "../../typescript/test/signin-realm.js";
import { MaturaProvider, OrganisationSwitcher, SignOutButton, UserMenu, useUser } from "../src/index.js";

let realm: Realm;
let browser: Browser;
const wrapper = ({ children }: { children: ReactNode }) => <MaturaProvider>{children}</MaturaProvider>;

const start = (options = {}) => {
  realm = new Realm();
  browser = new Browser(app(createSignIn(realm.options(options))), realm);
};

beforeEach(() => {
  start();
  vi.stubGlobal("fetch", (url: string, init: RequestInit = {}) => browser.send(
    new URL(url, APP).href.slice(APP.length), { ...(init.headers as Record<string, string>), ...OWN, "sec-fetch-mode": "cors" },
    init.body ? Object.fromEntries(new URLSearchParams(String(init.body))) : undefined,
  ));
});

it("knows who is signed in, and who is not", async () => {
  const out = renderHook(() => useUser(), { wrapper }).result;
  await waitFor(() => expect(out.current.status).toBe("signed-out"));
  await browser.signIn();
  await act(() => out.current.refresh());
  expect(out.current).toMatchObject({ status: "signed-in", user: { id: "ana", email: "ana@acme.test", name: "Ana" } });
  expect(out.current.can("note.read")).toBe(true);
});

it("asks for permissions the token only refers to", async () => {
  start({ rolePermissions: () => ["note.write"] });
  realm.claims = { perms: undefined, perms_ref: "roles" };
  await browser.signIn();
  const { result } = renderHook(() => {
    const { can, permissions, error } = useUser();
    return { write: can("note.write"), drop: can("note.delete"), permissions, error };
  }, { wrapper });
  await waitFor(() => expect(result.current).toEqual({ write: true, drop: false, permissions: [], error: null }));
});

it("switches, chooses and signs out", async () => {
  await browser.signIn();
  render(<><OrganisationSwitcher /><UserMenu /><SignOutButton>Bye</SignOutButton></>, { wrapper });
  const select = await screen.findByRole("combobox");
  fireEvent.change(select, { target: { value: "beta" } });
  fireEvent.click(screen.getByRole("button", { name: "Switch organisation" }));
  await waitFor(() => expect(went).toEqual(["reload"]));
  expect(await (await browser.send("/auth/me")).json()).toMatchObject({ organisation: BETA });

  fireEvent.change(select, { target: { value: "@choose" } });
  fireEvent.click(screen.getByRole("button", { name: "Switch organisation" }));
  await waitFor(() => expect(went[1]).toBe("/auth/sign-in?organisation=%40choose&return_to=%2Fnotes%2F5%3Ftab%3Da%2520b"));

  fireEvent.click(screen.getByRole("button", { name: "Bye" }));
  await waitFor(() => expect(went[2]).toBe("/"));
  expect(browser.cookies.size).toBe(0);
  expect(submitted).toEqual([]);
});

it("goes to sign-in for an organisation that needs a second factor", async () => {
  await browser.signIn();
  render(<OrganisationSwitcher returnTo="/notes" />, { wrapper });
  fireEvent.change(await screen.findByRole("combobox"), { target: { value: "beta" } });
  realm.refuse = { status: 403, body: { error: "access_denied", error_description: "mfa_required" } };
  fireEvent.click(screen.getByRole("button"));
  await waitFor(() => expect(went).toEqual(["/auth/sign-in?step_up=1&organisation=beta&return_to=%2Fnotes"]));
});
