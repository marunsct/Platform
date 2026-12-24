// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The launcher, self sign-up (the join page and sign-up links) and the second-factor rule (access features §1, §3, §4).
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { problem, renderPortal, signedIn, type Role, type Routes } from "../test/harness";
import { linkBody } from "../app/SignupLinks";
import { domainRule, JoinStart, takeJoinCode } from "./Join";

const tenantApps = (apps: string[]) => ({ body: { items: apps.map((app) => ({ tenant_id: "t1", app_id: app, app, status: "enabled", version: 1 })) } });

function overview(role: Role, launcher: unknown[], over: Routes = {}): Routes {
  return {
    ...signedIn(role),
    "GET /v1/tenants/t1/members": { body: { items: [] } },
    "GET /v1/tenants/t1/apps": tenantApps(["notes"]),
    "GET /v1/tenants/t1/workspaces": { body: { items: [] } },
    "GET /v1/tenants/t1/invitations": { body: { items: [] } },
    "GET /v1/tenants/t1/support-access": { body: { items: [] } },
    "GET /v1/tenants/t1/launcher": { body: { items: launcher } },
    ...over,
  };
}

const notes = { app: "notes", name: "Notes", description: "Take notes", url: "https://notes.example.com/login?org=acme", roles: ["viewer"], launchable: true, state: "ready" };

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
});

describe("the launcher", () => {
  it("is the first section of the organisation's home: one link per app, opened in the same tab", async () => {
    renderPortal("/t/t1", overview("member", [notes, { ...notes, app: "wiki", name: "Wiki", url: "https://wiki.example.com/", state: "setting-up" }]));
    const list = await screen.findByRole("list", { name: "Apps" });
    const link = within(list).getByRole("link", { name: "Open Notes" });
    expect(link.getAttribute("href")).toBe("https://notes.example.com/login?org=acme");
    expect(link.getAttribute("target")).toBeNull();
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");
    expect(within(list).queryByRole("link", { name: "Open Wiki" })).toBeNull(); // still being set up
    expect(list.textContent).toContain("being set up");
  });

  it("never links an address that is not http(s)", async () => {
    renderPortal("/t/t1", overview("member", [{ ...notes, url: "javascript:alert(1)" }]));
    const list = await screen.findByRole("list", { name: "Apps" });
    expect(within(list).queryByRole("link")).toBeNull();
  });

  it("shows owners an app without a launch address, with where to manage it", async () => {
    renderPortal("/t/t1", overview("owner", [{ app: "plain", name: "Plain", roles: ["boss"], launchable: false, reason: "no-launch-url" }]));
    const list = await screen.findByRole("list", { name: "Apps" });
    expect(list.textContent).toContain("This app has no launch address");
    expect(within(list).getByRole("link", { name: "Manage app access" }).getAttribute("href")).toBe("/portal/t/t1/apps");
  });

  it("tells a member with no role in any app whom to ask, and says when there are no apps", async () => {
    renderPortal("/t/t1", overview("member", []));
    expect(await screen.findByText("You have no role in any app here. Ask an admin of Acme.")).toBeTruthy();
  });

  it("offers an admin to enable an app when none is", async () => {
    renderPortal("/t/t1", overview("admin", [], { "GET /v1/tenants/t1/apps": tenantApps([]) }));
    expect(await screen.findByText("No apps yet")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Enable an app" })).toBeTruthy();
  });

  it("links Matura's launch address, which records the organisation, and never another address on this origin", async () => {
    const launch = { ...notes, url: "/v1/launch?t=eyJr.c2ln", app_url: notes.url };
    renderPortal("/t/t1", overview("member", [launch, { ...notes, app: "wiki", name: "Wiki", url: "/portal/t/t1/members" }]));
    const list = await screen.findByRole("list", { name: "Apps" });
    expect(within(list).getByRole("link", { name: "Open Notes" }).getAttribute("href")).toBe("/v1/launch?t=eyJr.c2ln");
    expect(within(list).queryByRole("link", { name: "Open Wiki" })).toBeNull();
  });

  it("asks again, with one click on a fresh link, when the launch address sent the person back", async () => {
    const launch = { ...notes, url: "/v1/launch?t=fresh.sig" };
    renderPortal("/t/t1?open=notes&launch=expired", overview("member", [launch]));
    expect(await screen.findByText("Open Notes in Acme?")).toBeTruthy();
    expect(screen.getByText("The link you followed had expired.")).toBeTruthy();
    const again = screen.getAllByRole("link", { name: /Open Notes/ }).map((a) => a.getAttribute("href"));
    expect(again).toEqual(["/v1/launch?t=fresh.sig", "/v1/launch?t=fresh.sig"]); // the question's button and the tile
  });

  it("says why an app cannot be opened when it is no longer in the launcher", async () => {
    renderPortal("/t/t1?open=notes&launch=app_unavailable", overview("member", []));
    expect(await screen.findByText("You cannot open notes here now.")).toBeTruthy();
    expect(screen.getByText(/it was switched off, or you no longer hold a role in it/)).toBeTruthy();
  });

  it("asks nothing for the Apps menu until it is opened", async () => {
    const { calls } = renderPortal("/t/t1/members", overview("member", [notes]));
    const menu = await screen.findByRole("button", { name: "Apps" });
    await screen.findByRole("heading", { level: 1, name: "Members" });
    expect(calls.filter((c) => c.includes("/launcher"))).toEqual([]);
    fireEvent.click(menu);
    expect((await screen.findByRole("menuitem", { name: /Notes/ })).getAttribute("href")).toBe(notes.url);
  });
});

describe("creating an organisation", () => {
  it("is not offered to a person maturad says may not create one", async () => {
    const routes = signedIn(null);
    routes["GET /v1/me"] = { body: { user: { id: "u1", email: "ann@acme.test" }, operator: false, tenant_signup: "open", can_create_tenant: false } };
    renderPortal("/", routes);
    await screen.findByText("You are not in any organisation yet");
    expect(screen.queryByRole("button", { name: "Create an organisation" })).toBeNull();
  });

  it("falls back to tenant_signup with a maturad that does not say", async () => {
    const routes = signedIn(null);
    routes["GET /v1/me"] = { body: { user: { id: "u1", email: "ann@acme.test" }, operator: false, tenant_signup: "open" } };
    renderPortal("/", routes);
    expect(await screen.findByRole("button", { name: "Create an organisation" })).toBeTruthy();
  });
});

describe("the second-factor rule", () => {
  const policy = { tenant_id: "t1", require_mfa: true, session_max_age: null, idle_timeout: null, allowed_email_domains: [], ip_allowlist: [], version: 2, updated_at: null };
  const routes = (role: Role, require_mfa: boolean): Routes => ({
    ...signedIn(role),
    "GET /v1/tenants/t1/support-access": { body: { items: [] } },
    "GET /v1/tenants/t1/members": { body: { items: [] } },
    "GET /v1/tenants/t1/entitlements": { body: { tenant_id: "t1", plan: null, limits: {}, overrides: {}, usage: { members: 1, workspaces: 1, agents: 0, apps: [], meters: [] } } },
    "GET /v1/tenants/t1/security-policy": { body: { ...policy, require_mfa } },
    "GET /v1/tenants/t1/sso": problem(404, "not-found", "not found"),
  });
  const box = async () => within(await screen.findByRole("form", { name: "Security policy" })).getByRole("checkbox", { name: "Require a second factor" }) as HTMLInputElement;

  it("is turned off by owners only: an admin cannot untick it", async () => {
    renderPortal("/t/t1/settings", routes("admin", true));
    expect((await box()).disabled).toBe(true);
    expect(screen.getByText("Only owners turn this off.")).toBeTruthy();
  });

  it("may be turned on by an admin, and off by an owner", async () => {
    renderPortal("/t/t1/settings", routes("admin", false));
    const b = await box();
    expect(b.disabled).toBe(false);
    fireEvent.click(b);
    expect(screen.getByRole("note").textContent).toContain("set one up at their next sign-in");
  });

  it("is an owner's to untick", async () => {
    renderPortal("/t/t1/settings", routes("owner", true));
    expect((await box()).disabled).toBe(false);
  });

  it("is turned off only after a warning and a yes", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/settings", {
      ...routes("owner", true),
      "PUT /v1/tenants/t1/security-policy": (body) => {
        sent.push(body);
        return { body: { ...policy, require_mfa: false, version: 3 } };
      },
    });
    const b = await box();
    expect(screen.queryByText(/sign in with a password alone/)).toBeNull();
    fireEvent.click(b);
    expect(screen.getByText(/^People will sign in with a password alone/)).toBeTruthy();
    const save = () => fireEvent.click(screen.getByRole("button", { name: "Save security policy" }));
    save();
    const asked = await screen.findByRole("dialog", { name: "Stop requiring a second factor?" });
    fireEvent.click(within(asked).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(sent).toEqual([]);
    save();
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Stop requiring it" }));
    await screen.findByText("Security policy saved");
    expect(sent).toMatchObject([{ require_mfa: false }]);
    expect(screen.queryByRole("dialog")).toBeNull();
  });
});

describe("the join page before sign-in", () => {
  const store = () => {
    const m = new Map<string, string>();
    return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k), m };
  };
  const reply = (status: number, body: unknown) => vi.fn(async () => new Response(JSON.stringify(body), { status })) as unknown as typeof fetch;

  it("takes the code out of the address and keeps it for the trip to Keycloak", () => {
    const s = store();
    const replace = vi.fn();
    expect(takeJoinCode(s, { search: "?code=abc&x=1", pathname: "/portal/join" }, replace)).toBe("abc");
    expect(replace).toHaveBeenCalledWith("/portal/join?x=1");
    expect(takeJoinCode(s, { search: "", pathname: "/portal/join" }, replace)).toBe("abc");
  });

  it("names the organisation and offers the ways in, each carrying the code", async () => {
    history.replaceState(null, "", "/portal/join?code=c0de");
    const s = store();
    const startSignIn = vi.fn();
    const preview = { tenant_name: "Acme", email_verification: "required", allowed_email_domains: ["customer.test"], social: ["google"], registration: true };
    render(<JoinStart startSignIn={startSignIn} storage={s} doFetch={reply(200, preview)} />);
    expect(await screen.findByRole("heading", { name: "Join Acme" })).toBeTruthy();
    expect(location.search).toBe(""); // the code left the address bar
    expect(screen.getByText(/For email addresses at customer.test/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Create an account" }));
    expect(startSignIn).toHaveBeenLastCalledWith({ prompt: "create", matura_signup: "c0de" });
    fireEvent.click(screen.getByRole("button", { name: "Continue with Google" }));
    expect(startSignIn).toHaveBeenLastCalledWith({ kc_idp_hint: "google", matura_signup: "c0de" });
    fireEvent.click(screen.getByRole("button", { name: "I already have an account" }));
    expect(startSignIn).toHaveBeenLastCalledWith({ matura_signup: "c0de" });
  });

  it("hides account creation where the realm takes no new accounts", async () => {
    history.replaceState(null, "", "/portal/join?code=c0de");
    const preview = { tenant_name: "Acme", email_verification: "required", allowed_email_domains: [], social: [], registration: false };
    render(<JoinStart startSignIn={vi.fn()} storage={store()} doFetch={reply(200, preview)} />);
    await screen.findByRole("heading", { name: "Join Acme" });
    expect(screen.queryByRole("button", { name: "Create an account" })).toBeNull();
  });

  it("says a closed link is closed, whatever the reason", async () => {
    history.replaceState(null, "", "/portal/join?code=old");
    render(<JoinStart startSignIn={vi.fn()} storage={store()} doFetch={reply(410, { type: "urn:matura:problem:signup-closed" })} />);
    expect(await screen.findByText("This sign-up link is no longer open")).toBeTruthy();
  });

  it("puts a domain rule in words", () => {
    expect(domainRule({ allowed_email_domains: [] })).toBeNull();
    expect(domainRule({ allowed_email_domains: ["a.test", "b.test", "c.test"] })).toBe("For email addresses at a.test, b.test or c.test.");
  });
});

describe("the join page, signed in", () => {
  const preview = { tenant_name: "Acme", email_verification: "required", allowed_email_domains: [], social: [], registration: true };
  const joined = { membership: { tenant_id: "t9", user_id: "u1", tenant_role: "member" }, tenant: { id: "t9", slug: "acme", name: "Acme" }, joined: true };

  it("joins at once after a way in was chosen, and opens the organisation", async () => {
    sessionStorage.setItem("matura.portal.signup", "c0de");
    sessionStorage.setItem("matura.portal.signup.intent", "c0de");
    const sent: unknown[] = [];
    renderPortal("/join", {
      ...signedIn(null),
      "GET /signup/preview": { body: preview },
      "POST /v1/signup:join": (body) => {
        sent.push(body);
        return { body: joined };
      },
      "GET /v1/tenants/t9": { body: { id: "t9", slug: "acme", name: "Acme" } },
    });
    await waitFor(() => expect(sent).toEqual([{ code: "c0de" }]));
    await waitFor(() => expect(sessionStorage.getItem("matura.portal.signup")).toBeNull());
  });

  it("asks someone who was already signed in, then joins", async () => {
    sessionStorage.setItem("matura.portal.signup", "c0de");
    const sent: unknown[] = [];
    renderPortal("/join", {
      ...signedIn(null),
      "GET /signup/preview": { body: preview },
      "POST /v1/signup:join": (body) => {
        sent.push(body);
        return { body: joined };
      },
    });
    expect(await screen.findByRole("heading", { name: "Join Acme as ann@acme.test?" })).toBeTruthy();
    expect(sent).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Join Acme" }));
    await waitFor(() => expect(sent).toEqual([{ code: "c0de" }]));
  });

  it("says in words why a join was refused", async () => {
    sessionStorage.setItem("matura.portal.signup", "c0de");
    sessionStorage.setItem("matura.portal.signup.intent", "c0de");
    renderPortal("/join", {
      ...signedIn(null),
      "GET /signup/preview": { body: preview },
      "POST /v1/signup:join": problem(402, "plan-limit", "the plan allows 5 members"),
    });
    expect(await screen.findByText("Acme has no free seats")).toBeTruthy();
  });

  it("asks when the way in was chosen for another link", async () => {
    sessionStorage.setItem("matura.portal.signup", "c0de");
    sessionStorage.setItem("matura.portal.signup.intent", "0ther");
    const { calls } = renderPortal("/join", { ...signedIn(null), "GET /signup/preview": { body: preview } });
    expect(await screen.findByRole("heading", { name: "Join Acme as ann@acme.test?" })).toBeTruthy();
    expect(calls.some((c) => c.startsWith("POST"))).toBe(false);
  });

  it.each([
    ["plan-limit", 402, true],
    ["conflict", 503, true],
    ["signup-closed", 410, false],
    ["signup-removed", 403, false],
  ])("leads on from a join refused with %s", async (code, status, again) => {
    sessionStorage.setItem("matura.portal.signup", "c0de");
    sessionStorage.setItem("matura.portal.signup.intent", "c0de");
    let refuse = true;
    renderPortal("/join", {
      ...signedIn(null),
      "GET /signup/preview": { body: preview },
      "POST /v1/signup:join": () => (refuse ? problem(status, code, "no") : { body: joined }),
    });
    expect((await screen.findByRole("link", { name: "Your organisations" })).getAttribute("href")).toBe("/portal/organisations");
    expect(sessionStorage.getItem("matura.portal.signup.intent")).toBeNull(); // it is asked next time
    const button = screen.queryByRole("button", { name: "Try again" });
    expect(!!button).toBe(again);
    if (!button) return;
    refuse = false;
    fireEvent.click(button);
    await waitFor(() => expect(sessionStorage.getItem("matura.portal.signup")).toBeNull());
  });

  it("offers to sign in as someone else for another domain", async () => {
    sessionStorage.setItem("matura.portal.signup", "c0de");
    sessionStorage.setItem("matura.portal.signup.intent", "c0de");
    const { auth } = renderPortal("/join", {
      ...signedIn(null),
      "GET /signup/preview": { body: preview },
      "POST /v1/signup:join": problem(403, "signup-domain", "other addresses"),
    });
    fireEvent.click(await screen.findByRole("button", { name: "Sign in as someone else" }));
    expect(auth.signOut).toHaveBeenCalled();
  });
});

describe("sign-up links", () => {
  const link = { id: "l1", tenant_id: "t1", label: "Demo", app_roles: [], grant_defaults: true, allowed_email_domains: [], email_verification: "required", max_uses: 25, used: 3, expires_at: "2026-12-07T00:00:00Z", state: "active", created_by: "u1", created_by_email: "ann@acme.test", revoked_at: null, members: 3, version: 1, created_at: "2026-11-30T00:00:00Z", url: "https://matura.test/portal/join?code=c0de" };
  const routes = (items: unknown[], over: Routes = {}): Routes => ({
    ...signedIn("admin"),
    "GET /v1/tenants/t1/support-access": { body: { items: [] } },
    "GET /v1/tenants/t1/invitations": { body: { items: [] } },
    "GET /v1/tenants/t1/signup-links": { body: { allowed: true, unverified_allowed: false, max_uses: 1000, items } },
    "GET /v1/tenants/t1/apps": tenantApps([]),
    "GET /v1/apps": { body: { items: [] } },
    ...over,
  });
  const section = () => screen.findByRole("region", { name: "Self sign-up" });

  it("are off until someone makes one", async () => {
    renderPortal("/t/t1/invitations", routes([]));
    const s = await section();
    await waitFor(() => expect(s.textContent).toContain("Off."));
    expect(within(s).getByRole("button", { name: "Turn on" })).toBeTruthy();
  });

  it("are made with the dialog's limits, and the address is shown to copy", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/invitations", routes([], {
      "POST /v1/tenants/t1/signup-links": (body) => {
        sent.push(body);
        return { status: 201, body: link };
      },
    }));
    fireEvent.click(await within(await section()).findByRole("button", { name: "Turn on" }));
    const dialog = await screen.findByRole("dialog", { name: "New sign-up link" });
    fireEvent.change(within(dialog).getByLabelText("Label"), { target: { value: "Demo" } });
    fireEvent.change(within(dialog).getByLabelText("How many people"), { target: { value: "2" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Make link" }));
    await waitFor(() =>
      expect(sent).toEqual([{ label: "Demo", max_uses: 2, app_roles: [], grant_defaults: false, allowed_email_domains: [], email_verification: "required", expires_in: 7 * 24 * 3600 }]),
    );
    expect(((await screen.findByLabelText("Sign-up link")) as HTMLInputElement).value).toBe(link.url);
  });

  it("start from an empty dialog each time, without the last refusal", async () => {
    renderPortal("/t/t1/invitations", routes([], { "POST /v1/tenants/t1/signup-links": problem(422, "invalid", "the plan allows no more links") }));
    const open = async () => fireEvent.click(await within(await section()).findByRole("button", { name: "Turn on" }));
    const dialog = async () => within(await screen.findByRole("dialog", { name: "New sign-up link" }));
    await open();
    let d = await dialog();
    fireEvent.change(d.getByLabelText("Label"), { target: { value: "Demo" } });
    fireEvent.change(d.getByLabelText("How many people"), { target: { value: "2" } });
    fireEvent.click(d.getByRole("button", { name: "Make link" }));
    await d.findByRole("alert");
    fireEvent.click(d.getByRole("button", { name: "Cancel" }));
    await open();
    d = await dialog();
    expect(d.getByLabelText("Label")).toHaveProperty("value", "");
    expect(d.getByLabelText("How many people")).toHaveProperty("value", "25");
    expect(d.queryByRole("alert")).toBeNull();
  });

  it("are ended with an offer to remove those who joined", async () => {
    const asked: string[] = [];
    const { calls } = renderPortal("/t/t1/invitations", routes([link], {
      "DELETE /v1/tenants/t1/signup-links/l1": () => {
        asked.push("end");
        return { body: { removed: 3 } };
      },
    }));
    const s = await section();
    await waitFor(() => expect(s.textContent).toContain("On: 1 link"));
    fireEvent.click(within(s).getByRole("button", { name: "End link" }));
    const confirm = await screen.findByRole("dialog", { name: "End “Demo”?" });
    fireEvent.click(within(confirm).getByRole("checkbox", { name: "Also remove the 3 people who joined with it" }));
    fireEvent.click(within(confirm).getByRole("button", { name: "End link" }));
    await waitFor(() => expect(calls).toContain("DELETE /v1/tenants/t1/signup-links/l1?remove_members=true"));
  });
});

describe("a sign-up link's request", () => {
  it("is refused without a label or a number of people", () => {
    const f = { label: "", expiry: "7d" as const, date: "", uses: "25", domains: "", chosen: {} };
    expect(typeof linkBody(f)).toBe("string");
    expect(typeof linkBody({ ...f, label: "x", uses: "0" })).toBe("string");
  });
  it("takes a date as the end of that day, and domains as a list", () => {
    const body = linkBody({ label: "x", expiry: "date", date: "2030-01-02", uses: "5", domains: "a.test, b.test", chosen: { notes: "viewer", wiki: "" }, collections: ["c1"] });
    expect(body).toMatchObject({ allowed_email_domains: ["a.test", "b.test"], app_roles: [{ app: "notes", role: "viewer" }], collections: ["c1"], grant_defaults: false });
    expect((body as { expires_at: string }).expires_at.startsWith("2030-01-0")).toBe(true);
    expect(typeof linkBody({ label: "x", expiry: "date", date: "2000-01-01", uses: "5", domains: "", chosen: {} }, Date.parse("2026-01-01"))).toBe("string");
  });
});
