// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// An organisation's portal, where its members land, and its settings
// (docs/review/2026-11-30-portals-roles-linking.md §1.2, §1.3).
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { accentColour, logoSource, supportAddress } from "../app/branding";
import { accentProblem } from "./settings/Portal";
import { leaveFor, safePortalAddress } from "../app/portalAddress";
import { problem, renderPortal, signedIn, type Role, type Routes } from "../test/harness";

vi.mock("../app/portalAddress", async (original) => ({ ...(await original<typeof import("../app/portalAddress")>()), leaveFor: vi.fn() }));

const org = (id: string, slug: string, over: Record<string, unknown> = {}) => ({
  id, slug, name: slug[0]!.toUpperCase() + slug.slice(1), kind: "company", status: "active", plan: null, data_mode_default: "shared",
  version: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z", tenant_role: "member", ...over,
});

const logo = "data:image/png;base64,iVBORw0KGgo=";
const info = (role: Role = "member", over: Record<string, unknown> = {}) => ({
  organisation: { id: "t1", slug: "acme", name: "Acme", logo, accent: "#1a7f6b", welcome: "Good to see you.", support_url: "mailto:help@acme.test", ...over },
  me: { id: "u1", name: "Ann", email: "ann@acme.test", tenant_role: role },
  portal: { mode: "builtin", url: "https://matura.test/portal/o/acme" },
  links: { account: "https://matura.test/portal/account", organisations: "https://matura.test/portal/organisations" },
});
const notes = { app: "notes", name: "Notes", description: "Take notes", url: "https://notes.example.com/?org=acme", roles: ["viewer"], state: "ready" };

function portal(role: Role = "member", apps: unknown[] = [notes], over: Routes = {}): Routes {
  return {
    ...signedIn(role),
    "GET /v1/me/tenants": { body: { items: [org("t1", "acme", { tenant_role: role })] } },
    "GET /v1/portal/acme": { body: info(role) },
    "GET /v1/portal/acme/apps": { body: { items: apps } },
    ...over,
  };
}

const heading = (name: string) => screen.findByRole("heading", { level: 1, name });
const menuOf = async (button: RegExp | string) => {
  fireEvent.click(await screen.findByRole("button", { name: button }));
  return within(screen.getByRole("menu"));
};
const items = (menu: Awaited<ReturnType<typeof menuOf>>) => menu.getAllByRole("menuitem").map((i: HTMLElement) => i.textContent);

beforeEach(() => {
  localStorage.clear();
  vi.mocked(leaveFor).mockClear();
});

describe("the line about separation on an app's tile", () => {
  it("says how the app keeps organisations apart, in words that a screen reader reads with the tile", async () => {
    const tagged = { ...notes, isolation: { level: "verified_by_probes", label: "Verified by probes (reported)", short: "Verified by probes (reported), 2 Dec 2026" } };
    renderPortal("/o/acme", portal("member", [tagged, { ...notes, app: "plain", name: "Plain" }]));
    const list = await screen.findByRole("list", { name: "Apps" });
    const link = within(list).getByRole("link", { name: "Open Notes" });
    expect(within(list).getByText("Separation between organisations: Verified by probes (reported), 2 Dec 2026")).toBeTruthy();
    // the tile's name is "Open Notes": the line is its description, so that it is still read
    const described = link.getAttribute("aria-describedby")!;
    expect(document.getElementById(described)!.textContent).toBe("Separation between organisations: Verified by probes (reported), 2 Dec 2026");
    // an app without one (it could not be read) shows none and claims nothing
    expect(within(list).getByRole("link", { name: "Open Plain" }).getAttribute("aria-describedby")).toBeNull();
    expect(list.textContent).not.toMatch(/Separation between organisations.*Separation between organisations/);
  });
});

describe("an organisation's portal", () => {
  it("shows the branding and the member's apps, without the admin navigation", async () => {
    const { container } = renderPortal("/o/acme", portal());
    const list = await screen.findByRole("list", { name: "Apps" });
    const link = within(list).getByRole("link", { name: "Open Notes" });
    expect(link.getAttribute("href")).toBe(notes.url);
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");
    expect(link.getAttribute("target")).toBeNull();
    expect(list.textContent).toContain("viewer");
    screen.getByText("Good to see you.");
    expect(container.querySelector("header img")!.getAttribute("src")).toBe(logo);
    expect(container.querySelector<HTMLElement>("[data-accent-line]")!.style.backgroundColor).toBe("rgb(26, 127, 107)");
    expect(screen.getByRole("link", { name: "Support" }).getAttribute("href")).toBe("mailto:help@acme.test");
    screen.getByText("Powered by Matura");
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(screen.queryByRole("link", { name: "Members" })).toBeNull();
    expect(screen.queryByRole("button", { name: /Search or jump to/ })).toBeNull();
    expect(screen.queryByRole("searchbox")).toBeNull();
    await waitFor(() => expect(document.title).toBe("Your apps · Acme · Matura"));
    expect(localStorage.getItem("matura.portal.tenant")).toBe("t1");
  });

  it("marks an app being set up, and never links an address that is not http(s)", async () => {
    renderPortal("/o/acme", portal("member", [{ ...notes, url: "javascript:alert(1)" }, { ...notes, app: "wiki", name: "Wiki", url: undefined, state: "setting-up" }]));
    const list = await screen.findByRole("list", { name: "Apps" });
    expect(within(list).queryByRole("link")).toBeNull();
    expect(list.textContent).toContain("being set up");
  });

  it("shows nothing it would not trust of the branding", async () => {
    const { container } = renderPortal("/o/acme", portal("member", [], { "GET /v1/portal/acme": { body: info("member", { logo: "https://evil.test/x.png", accent: "red", support_url: "javascript:alert(1)" }) } }));
    await screen.findByText("No apps yet");
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector<HTMLElement>("[data-accent-line]")!.style.backgroundColor).toBe("");
    expect(screen.queryByRole("link", { name: /support/i })).toBeNull();
  });

  it("tells a member without an app whom to ask, with the support link", async () => {
    renderPortal("/o/acme", portal("member", []));
    await screen.findByText("No apps yet");
    screen.getByText("You have no access to an app in Acme. Ask one of its admins.");
    expect(screen.getByRole("link", { name: "Contact support" }).getAttribute("href")).toBe("mailto:help@acme.test");
  });

  it("has a search above eight apps", async () => {
    const many = Array.from({ length: 9 }, (_, i) => ({ ...notes, app: `a${i}`, name: `App ${i}` }));
    renderPortal("/o/acme", portal("member", many));
    const box = await screen.findByRole("searchbox", { name: "Search apps" });
    fireEvent.change(box, { target: { value: "app 4" } });
    expect(within(screen.getByRole("list", { name: "Apps" })).getAllByRole("link")).toHaveLength(1);
    fireEvent.change(box, { target: { value: "nowhere" } });
    expect(screen.getByRole("status").textContent).toBe("No app matches your search.");
  });

  it("offers to try again when the apps cannot be read", async () => {
    let fails = true;
    renderPortal("/o/acme", portal("member", [], { "GET /v1/portal/acme/apps": () => (fails ? problem(500, "internal", "broken") : { body: { items: [notes] } }) }));
    const retry = await screen.findByRole("button", { name: "Try again" });
    fails = false;
    fireEvent.click(retry);
    await screen.findByRole("link", { name: "Open Notes" });
  });

  it("answers another's organisation as it answers one that does not exist", async () => {
    renderPortal("/o/nothing", portal());
    await screen.findByText("Not a member of this organisation");
    expect(screen.queryByText("Nothing")).toBeNull();
    expect(localStorage.getItem("matura.portal.tenant")).toBeNull();
  });

  it("says that an organisation is suspended", async () => {
    const refused = problem(403, "tenant-suspended", "the organisation is suspended");
    renderPortal("/o/acme", portal("member", [], { "GET /v1/portal/acme": refused, "GET /v1/portal/acme/apps": refused }));
    await screen.findByText("Organisation suspended");
  });

  it("says that an organisation is pending deletion, and asks for none of its apps", async () => {
    const { calls } = renderPortal("/o/acme", portal("member", [], { "GET /v1/me/tenants": { body: { items: [org("t1", "acme", { status: "pending_deletion" })] } } }));
    await screen.findByText("Acme is pending deletion");
    expect(calls.filter((c) => c.endsWith("/apps"))).toEqual([]);
  });

  it("gives a member My account, the organisation's details and sign-out", async () => {
    const { auth } = renderPortal("/o/acme", portal());
    await screen.findByRole("list", { name: "Apps" });
    let menu = await menuOf("Account of Ann");
    expect(items(menu)).toEqual(["Your apps", "My account", "Light", "Dark", "System", "Organisation details", "Sign out"]);
    fireEvent.click(menu.getByRole("menuitem", { name: "Sign out" }));
    expect(auth.signOut).toHaveBeenCalled();
    fireEvent.click(menu.getByRole("menuitem", { name: "My account" }));
    await heading("My account");
    expect(screen.queryByRole("navigation")).toBeNull();
    screen.getByText("Powered by Matura");
    menu = await menuOf("Account of Ann");
    fireEvent.click(menu.getByRole("menuitem", { name: "Your apps" }));
    await heading("Your apps");
  });

  it("gives owners the admin pages, and operators the installation", async () => {
    renderPortal("/o/acme", portal("owner", [], { "GET /v1/me": { body: { user: { id: "u1", display_name: "Ann" }, operator: true } } }));
    await screen.findByText("No apps yet");
    expect(items(await menuOf("Account of Ann"))).toEqual(["Your apps", "My account", "Light", "Dark", "System", "Manage organisation", "Installation", "Sign out"]);
  });

  it("lists the person's organisations, each with its portal", async () => {
    const list = [org("t1", "acme"), org("t2", "globex", { portal: { mode: "external", url: "https://apps.globex.test/" } }), org("t3", "initech", { portal: { mode: "external", url: "http://initech.test/" } })];
    renderPortal("/o/acme", portal("member", [], { "GET /v1/me/tenants": { body: { items: list } } }));
    await screen.findByText("No apps yet");
    const menu = await menuOf("Organisations");
    const hrefs = menu.getAllByRole("menuitem").map((i) => i.getAttribute("href"));
    // an address this portal will not follow leads to Matura's portal instead
    expect(hrefs).toEqual(["/portal/o/acme", "https://apps.globex.test/", "/portal/o/initech", "/portal/organisations"]);
    expect(menu.getByRole("menuitem", { name: /Globex/ }).querySelector('[aria-label="its own portal"]')).toBeTruthy();
    expect(menu.getByRole("menuitem", { name: /Acme/ }).getAttribute("aria-current")).toBe("page");
  });
});

describe("where people land", () => {
  const mine = (t: ReturnType<typeof org>, over: Routes = {}) => portal("member", [notes], { "GET /v1/me/tenants": { body: { items: [t] } }, ...over });

  it("takes a member to the organisation's portal", async () => {
    const { router } = renderPortal("/", mine(org("t1", "acme")));
    await screen.findByRole("link", { name: "Open Notes" });
    expect(router.state.location.pathname).toBe("/o/acme");
    expect(leaveFor).not.toHaveBeenCalled();
  });

  it.each(["owner", "admin"])("takes an %s to the organisation's home", async (role) => {
    const { router } = renderPortal("/", mine(org("t1", "acme", { tenant_role: role })));
    await heading("Acme");
    expect(router.state.location.pathname).toBe("/t/t1");
  });

  it("sends a member to the organisation's own portal", async () => {
    renderPortal("/", mine(org("t1", "acme", { portal: { mode: "external", url: "https://apps.acme.test/start" } })));
    await waitFor(() => expect(leaveFor).toHaveBeenCalledWith("https://apps.acme.test/start"));
    expect(screen.getByRole("link", { name: "open the portal" }).getAttribute("href")).toBe("https://apps.acme.test/start");
  });

  it("keeps an owner here, and a member whose organisation's address is unsafe", async () => {
    renderPortal("/", mine(org("t1", "acme", { tenant_role: "owner", portal: { mode: "external", url: "https://apps.acme.test/" } })));
    await heading("Acme");
    cleanup();
    const { router } = renderPortal("/", mine(org("t1", "acme", { portal: { mode: "external", url: "javascript:alert(1)" } })));
    await screen.findByRole("link", { name: "Open Notes" });
    expect(router.state.location.pathname).toBe("/o/acme");
    expect(leaveFor).not.toHaveBeenCalled();
  });

  it("leads from the list of organisations to where the person lands in each", async () => {
    const list = [org("t1", "acme"), org("t2", "globex", { tenant_role: "admin" }), org("t3", "initech", { portal: { mode: "external", url: "https://apps.initech.test/" } })];
    renderPortal("/organisations", portal("member", [], { "GET /v1/me/tenants": { body: { items: list } } }));
    const links = within(await screen.findByRole("list", { name: "Organisations" })).getAllByRole("link");
    expect(links.map((l) => l.getAttribute("href"))).toEqual(["/portal/o/acme", "/portal/t/t2", "https://apps.initech.test/"]);
  });

  it("opens the portal from the switcher, and a member's chosen organisation on its portal", async () => {
    const list = [org("t1", "acme", { tenant_role: "owner" }), org("t2", "globex")];
    const { router } = renderPortal(
      "/t/t1",
      portal("member", [], { "GET /v1/me/tenants": { body: { items: list } }, "GET /v1/portal/globex": { body: info("member", { id: "t2", slug: "globex", name: "Globex" }) }, "GET /v1/portal/globex/apps": { body: { items: [] } } }),
    );
    fireEvent.click(await screen.findByRole("button", { name: /Acme/ }));
    const popup = within(screen.getByRole("dialog", { name: "Switch organisation" }));
    expect(popup.getByRole("link", { name: "Open the portal" }).getAttribute("href")).toBe("/portal/o/acme");
    fireEvent.click(popup.getByRole("option", { name: /Globex/ }));
    await screen.findByText("No apps yet");
    expect(router.state.location.pathname).toBe("/o/globex");
  });
});

describe("the guards", () => {
  it.each([
    "https://apps.acme.test/start",
    "http://localhost:3000/apps",
    "http://127.0.0.1/",
    "http://[::1]:8080/",
    "http://www.localhost/apps",
  ])("follow %s", (url) => expect(safePortalAddress(url)).toBe(url));

  it.each(["http://acme.test/", "http://localhost.evil.test/", "https://user:pw@acme.test/", "javascript:alert(1)", "data:text/html,x", "//evil.test", "/apps", ""])(
    "refuse %s",
    (url) => expect(safePortalAddress(url)).toBeUndefined(),
  );

  it("take only the branding they know", () => {
    expect(logoSource("data:image/svg+xml;base64,PHN2Zz4=")).toBeTruthy();
    expect(logoSource("data:text/html;base64,PHN2Zz4=")).toBeUndefined();
    expect(accentColour("#A0b1C2")).toBe("#A0b1C2");
    expect(accentColour("#fff")).toBeUndefined();
    expect(supportAddress("https://help.acme.test")).toBeTruthy();
    expect(supportAddress("http://help.acme.test")).toBeUndefined();
  });
});

describe("Settings: Portal", () => {
  const record = {
    tenant_id: "t1", mode: "builtin", address: "https://matura.test/portal/o/acme", logo: null, accent: null, welcome: "Hello", support_url: null,
    send_members: false, allowed: true, version: 3,
  };
  const connected = {
    ...record, mode: "external", external_url: "https://apps.acme.test/", redirect_uris: ["https://apps.acme.test/callback"], post_logout_redirect_uris: [],
    origins: ["https://apps.acme.test"], client_id: "matura-portal-t1", client: "confidential", connected: true,
  };
  const connection = { issuer: "https://id.test/realms/matura", api_url: "https://matura.test", organisation: "acme", client_id: "matura-portal-t1", client_secret: "s3cret" };

  function settings(role: Role, current: unknown, over: Routes = {}) {
    const sent: unknown[] = [];
    const routes: Routes = {
      ...signedIn(role),
      "GET /v1/tenants/t1/portal": { body: current },
      "PUT /v1/tenants/t1/portal": (body) => {
        sent.push(body);
        return { body: { ...(current as object), ...(body as object), version: 4 } };
      },
      "GET /v1/tenants/t1/support-access": { body: { items: [] } },
      "GET /v1/tenants/t1/members": { body: { items: [] } },
      ...over,
    };
    return { ...renderPortal("/t/t1/settings", routes), sent };
  }
  const section = async () => within(await screen.findByRole("region", { name: "Portal" }));
  const form = async (name: string) => within(await screen.findByRole("form", { name }));

  it("is not there with a maturad that has no portals", async () => {
    const { calls } = renderPortal("/t/t1/settings", signedIn("owner"));
    await waitFor(() => expect(calls).toContain("GET /v1/tenants/t1/portal"));
    await waitFor(() => expect(screen.queryByRole("region", { name: "Portal" })).toBeNull());
    expect(within(screen.getByRole("navigation", { name: "On this page" })).queryByRole("link", { name: "Portal" })).toBeNull();
  });

  it("shows the address and saves only the branding that changed", async () => {
    const { sent } = settings("admin", record);
    const s = await section();
    expect((await s.findByRole("textbox", { name: "Address of the portal" }) as HTMLInputElement).value).toBe(record.address);
    expect(s.getByRole("link", { name: "Open" }).getAttribute("href")).toBe(record.address);
    const f = await form("Branding");
    fireEvent.change(f.getByRole("textbox", { name: "Accent colour" }), { target: { value: "#1A7F6B" } });
    fireEvent.change(f.getByRole("textbox", { name: "Welcome line" }), { target: { value: "" } });
    fireEvent.change(f.getByLabelText("Logo file"), { target: { files: [new File(["png"], "logo.png", { type: "image/png" })] } });
    await f.findByRole("img", { name: "The logo" });
    fireEvent.click(f.getByRole("button", { name: "Save branding" }));
    await waitFor(() => expect(sent).toEqual([{ logo: "data:image/png;base64,cG5n", accent: "#1a7f6b", welcome: null }]));
    await screen.findByText("Portal branding saved");
  });

  it("refuses a logo of another kind or too large, and an address that is not one", async () => {
    const { sent } = settings("owner", record);
    const f = await form("Branding");
    const file = f.getByLabelText("Logo file");
    fireEvent.change(file, { target: { files: [new File(["x"], "logo.gif", { type: "image/gif" })] } });
    f.getByText("A logo is a PNG, SVG or WebP image.");
    fireEvent.change(file, { target: { files: [new File([new Uint8Array(65537)], "logo.png", { type: "image/png" })] } });
    f.getByText("A logo is at most 64 KB.");
    fireEvent.change(f.getByRole("textbox", { name: "Support link" }), { target: { value: "javascript:alert(1)" } });
    fireEvent.click(f.getByRole("button", { name: "Save branding" }));
    f.getByText("Start with https:// or mailto:.");
    expect(sent).toEqual([]);
  });

  it("says why the server refused", async () => {
    settings("owner", record, { "PUT /v1/tenants/t1/portal": problem(422, "invalid", "the accent colour is too pale") });
    const f = await form("Branding");
    fireEvent.change(f.getByRole("textbox", { name: "Accent colour" }), { target: { value: "#1a7f6b" } });
    fireEvent.click(f.getByRole("button", { name: "Save branding" }));
    expect((await f.findByRole("alert")).textContent).toContain("accent colour is too pale");
  });

  it("refuses an accent colour maturad would refuse, before sending it", async () => {
    const { sent } = settings("owner", record);
    const f = await form("Branding");
    for (const value of ["#ffffff", "#000000", "#ffee00", "#102a60"]) {
      fireEvent.change(f.getByRole("textbox", { name: "Accent colour" }), { target: { value } });
      f.getByText(/Too little contrast/);
      fireEvent.click(f.getByRole("button", { name: "Save branding" }));
    }
    expect(sent).toEqual([]);
  });

  it("judges accent colours as maturad does", () => {
    // the cases of internal/store/portal_test.go, and the form's own example
    for (const ok of ["#2563eb", "#0d7d72", "#c2410c", "#1d6fd8", "#1a7f6b"]) expect(accentProblem(ok), ok).toBeUndefined();
    for (const no of ["#0f766e", "#be185d", "#ffffff", "#fafafa", "#000000", "#111111", "2563eb", "#2563e", "red"]) expect(accentProblem(no), no).toBeTruthy();
  });

  it("takes a disconnected portal, which keeps its client and addresses, for one that is not connected", async () => {
    settings("owner", { ...connected, mode: "builtin", connected: false });
    const s = await section();
    expect(((await s.findByRole("radio", { name: "Matura's portal" })) as HTMLInputElement).checked).toBe(true);
    expect(s.queryByText("matura-portal-t1")).toBeNull();
    fireEvent.click(s.getByRole("radio", { name: "Our own portal" }));
    const f = await form("Our own portal");
    f.getByRole("button", { name: "Connect" });
    expect(s.queryByRole("button", { name: "Disconnect" })).toBeNull();
  });

  it("lets only owners connect a portal of their own", async () => {
    settings("admin", record);
    const s = await section();
    expect(((await s.findByRole("radio", { name: "Our own portal" })) as HTMLInputElement).matches(":disabled")).toBe(true);
    s.getByText("Only owners connect or change the organisation's own portal.");
  });

  it("shows admins a connected portal read-only", async () => {
    settings("admin", connected);
    const s = await section();
    await s.findByText("matura-portal-t1");
    expect(s.queryByRole("switch")).toBeNull();
    expect(s.queryByRole("button", { name: /Rotate|Disconnect|Save addresses/ })).toBeNull();
  });

  it("does not offer what the installation does not allow", async () => {
    settings("owner", { ...record, allowed: false });
    const s = await section();
    expect(((await s.findByRole("radio", { name: "Our own portal" })) as HTMLInputElement).disabled).toBe(true);
  });

  it("connects a portal and shows its settings once", async () => {
    const sent: unknown[] = [];
    const { qc } = settings("owner", record, {
      "PUT /v1/tenants/t1/portal": (body) => {
        sent.push(body);
        return { body: { ...connected, version: 4, connection } };
      },
    });
    fireEvent.click(await screen.findByRole("radio", { name: "Our own portal" }));
    const f = await form("Our own portal");
    fireEvent.click(f.getByRole("button", { name: "Connect" }));
    f.getByRole("alert");
    expect(sent).toEqual([]);
    fireEvent.change(f.getByRole("textbox", { name: "Portal address" }), { target: { value: "https://apps.acme.test/" } });
    fireEvent.change(f.getByRole("textbox", { name: "Return address 1" }), { target: { value: "https://apps.acme.test/callback" } });
    fireEvent.click(f.getByRole("radio", { name: "Its server" }));
    fireEvent.click(f.getByRole("button", { name: "Connect" }));
    await screen.findByDisplayValue("s3cret");
    expect(sent).toEqual([{ mode: "external", external_url: "https://apps.acme.test/", redirect_uris: ["https://apps.acme.test/callback"], post_logout_redirect_uris: [], client: "confidential" }]);
    expect((screen.getByRole("textbox", { name: "Settings block" }) as HTMLTextAreaElement).value).toContain("MATURA_PORTAL_CLIENT_SECRET=s3cret");
    expect(JSON.stringify(qc.getQueryData(["tenant", "t1", "portal"]) ?? {})).not.toContain("s3cret");
    fireEvent.click(screen.getByRole("button", { name: "I have copied it" }));
    await waitFor(() => expect(screen.queryByDisplayValue("s3cret")).toBeNull());
    expect(JSON.stringify(qc.getMutationCache().getAll().map((m) => m.state))).not.toContain("s3cret");
  });

  it("sends members there, rotates the secret and disconnects, asking first", async () => {
    const { sent, calls } = settings("owner", connected, {
      "POST /v1/tenants/t1/portal:rotate-secret": { body: { ...connection, client_secret: "n3w" } },
      "DELETE /v1/tenants/t1/portal/external": { status: 204 },
    });
    const s = await section();
    fireEvent.click(await s.findByRole("switch", { name: "Send members to this portal" }));
    await waitFor(() => expect(sent).toEqual([{ send_members: true }]));
    fireEvent.click(s.getByRole("button", { name: "Rotate secret" }));
    expect(calls.some((c) => c.startsWith("POST"))).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Rotate the secret" }));
    await screen.findByDisplayValue("n3w");
    fireEvent.click(screen.getByRole("button", { name: "I have copied it" }));
    fireEvent.click(s.getByRole("button", { name: "Disconnect" }));
    expect(calls.some((c) => c.startsWith("DELETE"))).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Disconnect the portal" }));
    await waitFor(() => expect(calls).toContain("DELETE /v1/tenants/t1/portal/external"));
  });

  it("turns sending off when the owner chooses Matura's portal", async () => {
    const { sent } = settings("owner", { ...connected, send_members: true });
    fireEvent.click(await screen.findByRole("radio", { name: "Matura's portal" }));
    await waitFor(() => expect(sent).toEqual([{ send_members: false }]));
  });
});
