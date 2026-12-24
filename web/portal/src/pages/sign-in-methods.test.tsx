// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// My account → Sign-in methods: the rows and their states, going to Keycloak, each way of coming back, and
// disconnecting after signing in again.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { RedirectingError, type Auth, type SignInReturn } from "../lib/auth";
import type { MyIdentities } from "../lib/types";
import { problem, renderPortal, signedIn, type Reply, type Routes } from "../test/harness";

const config = { auth: "oidc" as const, issuer: "https://id.test/realms/matura", client_id: "matura-console" };

type Provider = MyIdentities["providers"][number];
const google: Provider = { alias: "google", name: "Google", linked: false, enabled: true, can_unlink: false };
const linked: Provider = { ...google, linked: true, username: "ann@gmail.com", since: "2026-11-20T10:00:00Z", can_unlink: true };

const methods = (over: Partial<MyIdentities> = {}): MyIdentities => ({ password: true, passkeys: 0, providers: [google], organisation_sso: [], can_link: true, ...over });

function routes(m: MyIdentities, over: Routes = {}, secondFactor = false): Routes {
  return {
    ...signedIn("owner"),
    "GET /v1/me/mfa": { body: { configured: secondFactor, required: false, required_by: [] } },
    "GET /v1/me/identities": { body: m },
    "POST /v1/me/identities:sync": { body: m },
    ...over,
  };
}

function render(r: Routes, back: SignInReturn | null = null, path = "/account") {
  let pending = back;
  const login = vi.fn<Auth["login"]>(() => Promise.reject(new RedirectingError()));
  const auth: Partial<Auth> = {
    kind: "oidc",
    login,
    returned: () => pending,
    returnHandled: () => {
      pending = null;
    },
    identity: () => ({ sub: "u1" }),
  };
  window.history.replaceState(null, "", "/portal" + path);
  return { ...renderPortal(path, r, auth, { config }), login };
}

const section = () => screen.findByRole("region", { name: "Sign-in methods" });
const row = async (name: string) => within(await section()).findByRole("listitem", { name });
const identityCalls = (calls: string[]) => calls.filter((c) => c.includes("/v1/me/identities"));

describe("the rows", () => {
  it("shows the password, single sign-on and passkeys when no provider is on", async () => {
    render(routes(methods({ password: false, passkeys: 2, providers: [], organisation_sso: [{ organisation_id: "t1", organisation: "Acme", linked: true }] })));
    const password = await row("Password");
    expect(password.textContent).toContain("Not set");
    expect(within(password).getByRole("button", { name: "Set a password" })).toBeTruthy();
    expect((await row("Acme single sign-on")).textContent).toContain("Managed by Acme");
    const passkeys = await row("Passkeys");
    expect(passkeys.textContent).toContain("2 passkeys");
    expect(within(passkeys).getByRole("link", { name: "Manage passkeys" })).toBeTruthy();
    expect(within(await section()).getAllByRole("listitem")).toHaveLength(3);
  });

  it("shows providers, an organisation's single sign-on and the number of passkeys", async () => {
    render(routes(methods({ passkeys: 2, providers: [linked, { ...google, alias: "github", name: "GitHub" }], organisation_sso: [{ organisation_id: "t1", organisation: "Acme", linked: true }] })));
    expect((await row("Google")).textContent).toContain("Connected as ann@gmail.com since ");
    expect(within(await row("GitHub")).getByRole("button", { name: "Connect GitHub" })).toBeTruthy();
    const sso = await row("Acme single sign-on");
    expect(sso.textContent).toContain("Managed by Acme");
    expect(within(sso).queryByRole("button")).toBeNull();
    const passkeys = await row("Passkeys");
    expect(passkeys.textContent).toContain("2 passkeys");
    expect(within(passkeys).getByRole("link", { name: "Manage passkeys" }).getAttribute("href")).toBe("https://id.test/realms/matura/account/account-security/signing-in");
  });

  it("keeps the last way in: the button is off and says why", async () => {
    const { calls } = render(routes(methods({ password: false, providers: [{ ...linked, can_unlink: false, reason: "last-sign-in-method" }] })));
    const button = within(await row("Google")).getByRole("button", { name: "Disconnect Google" });
    expect(button.getAttribute("aria-disabled")).toBe("true");
    fireEvent.focus(button);
    expect((await screen.findByRole("tooltip")).textContent).toBe("This is your only way to sign in. Set a password first.");
    fireEvent.click(button);
    expect(screen.queryByRole("button", { name: "Disconnect" })).toBeNull();
    expect(calls.some((c) => c.startsWith("DELETE"))).toBe(false);
  });

  it("shows a provider that was turned off, which can still be disconnected", async () => {
    render(routes(methods({ providers: [{ ...linked, enabled: false }] })));
    const r = await row("Google");
    expect(r.textContent).toContain("turned off");
    expect(within(r).getByRole("button", { name: "Disconnect Google" }).getAttribute("aria-disabled")).toBeNull();
  });

  it("offers no connecting where only single sign-on is allowed", async () => {
    render(routes(methods({ can_link: false, reason: "sso-only" })));
    const r = await row("Google");
    expect(r.textContent).toContain("single sign-on only");
    expect(within(r).queryByRole("button")).toBeNull();
  });

  it("is on the account page of an organisation's portal too", async () => {
    render(routes(methods()), null, "/o/acme/account");
    expect(await row("Google")).toBeTruthy();
  });
});

describe("going to Keycloak", () => {
  it("connects with a sign-in at most five minutes old", async () => {
    const { login } = render(routes(methods()));
    fireEvent.click(await screen.findByRole("button", { name: "Connect Google" }));
    await waitFor(() => expect(login).toHaveBeenCalled());
    expect(login.mock.calls[0]).toEqual(["/portal/account", { kc_action: "idp_link:google", max_age: "300" }, undefined]);
  });

  it("asks for the second factor of an account that has one", async () => {
    const { login } = render(routes(methods(), {}, true), null, "/o/acme/account");
    fireEvent.click(await screen.findByRole("button", { name: "Connect Google" }));
    await waitFor(() => expect(login).toHaveBeenCalled());
    expect(login.mock.calls[0].slice(0, 2)).toEqual(["/portal/o/acme/account", { kc_action: "idp_link:google", max_age: "300", acr_values: "2" }]);
  });

  it("changes the password", async () => {
    const { login } = render(routes(methods()));
    fireEvent.click(within(await row("Password")).getByRole("button", { name: "Change" }));
    expect(login.mock.calls[0][1]).toEqual({ kc_action: "UPDATE_PASSWORD" });
  });
});

describe("coming back from Keycloak", () => {
  const back = (status: SignInReturn["status"], action = "idp_link:google") => ({ action, status });

  it.each([
    ["success", "Google connected"],
    ["cancelled", "Connecting was cancelled"],
    ["error", "Google was not connected"],
  ] as const)("records what changed and says so: %s", async (status, said) => {
    const m = methods({ providers: [status === "success" ? linked : google] });
    const { calls } = render(routes(m), back(status));
    await screen.findByText(said);
    await row("Google");
    // the sync is what reads the methods: the list is not asked for beside it
    expect(identityCalls(calls)).toEqual(["POST /v1/me/identities:sync"]);
  });

  it.each([
    ["success", "Password saved"],
    ["cancelled", "Your password was not changed"],
  ] as const)("says what came of changing the password: %s", async (status, said) => {
    render(routes(methods()), back(status, "UPDATE_PASSWORD"));
    await screen.findByText(said);
  });

  it("reads the list when the sync fails", async () => {
    const { calls } = render(routes(methods(), { "POST /v1/me/identities:sync": problem(502, "identity-provider", "Keycloak did not answer") }), back("cancelled"));
    await row("Google");
    expect(identityCalls(calls)).toEqual(["POST /v1/me/identities:sync", "GET /v1/me/identities"]);
  });
});

describe("disconnecting", () => {
  const confirm = async () => {
    fireEvent.click(await screen.findByRole("button", { name: "Disconnect Google" }));
    expect(screen.getByRole("dialog").textContent).toContain("You will no longer be able to sign in with ann@gmail.com.");
    fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  };
  const stepUp = (acr?: string): Reply => ({
    status: 401,
    body: { type: "urn:matura:problem:insufficient-user-authentication", detail: "Sign in again", max_age: 300, ...(acr ? { acr_values: acr } : {}) },
  });
  const m = methods({ providers: [linked] });

  it("is confirmed first", async () => {
    const { calls } = render(routes(m, { "DELETE /v1/me/identities/google": { status: 204 } }));
    await confirm();
    await screen.findByText("Google disconnected");
    expect(calls).toContain("DELETE /v1/me/identities/google");
  });

  it.each([
    [undefined, { max_age: "300" }],
    ["2", { max_age: "300", acr_values: "2" }],
  ])("signs in again when the server asks, keeping what to do (acr_values %s)", async (acr, extra) => {
    const { login, auth } = render(routes(m, { "DELETE /v1/me/identities/google": stepUp(acr) }));
    await confirm();
    await waitFor(() => expect(login).toHaveBeenCalled());
    expect(login.mock.calls[0]).toEqual(["/portal/account", extra, { unlink: "google", sub: "u1" }]);
    expect(auth.reauthenticate).not.toHaveBeenCalled();
  });

  it("does it on the return, then records what changed", async () => {
    const { calls } = render(routes(methods(), { "DELETE /v1/me/identities/google": { status: 204 } }), { resume: { unlink: "google", sub: "u1" } });
    await screen.findByText("Google disconnected");
    await row("Google");
    expect(identityCalls(calls)).toEqual(["DELETE /v1/me/identities/google", "POST /v1/me/identities:sync"]);
  });

  it("does not go round again when the new sign-in is refused too", async () => {
    const { login } = render(routes(m, { "DELETE /v1/me/identities/google": stepUp("2") }), { resume: { unlink: "google", sub: "u1" } });
    await screen.findByText("Google was not disconnected");
    await row("Google");
    expect(login).not.toHaveBeenCalled();
  });

  it("does nothing for another account than the one that asked", async () => {
    const { calls } = render(routes(m), { resume: { unlink: "google", sub: "someone-else" } });
    await row("Google");
    expect(identityCalls(calls)).toEqual(["POST /v1/me/identities:sync"]);
  });

  it("offers a password when it is the only way in", async () => {
    const { login } = render(routes(m, { "DELETE /v1/me/identities/google": problem(409, "last-sign-in-method", "Google is your only way to sign in.") }));
    await confirm();
    await screen.findByText("Set a password first");
    fireEvent.click(screen.getByRole("button", { name: "Set a password" }));
    expect(login.mock.calls[0][1]).toEqual({ kc_action: "UPDATE_PASSWORD" });
  });
});
