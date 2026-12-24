// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Settings: the security policy and the SSO-only switch; the operator's lifting of an IP allow-list.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Role, type Routes } from "../test/harness";

const stored = { tenant_id: "t1", require_mfa: true, session_max_age: 3601, idle_timeout: null, allowed_email_domains: ["acme.test"], ip_allowlist: ["10.0.0.0/8"], version: 7, updated_at: null };
const connection = { tenant_id: "t1", alias: "t-acme", protocol: "oidc", display_name: "Acme Okta", sso_only: false, default_tenant_role: "member", version: 3, config: {}, idp_hint: "t-acme", redirect_uri: "https://kc.test/cb", has_client_secret: true };

function routes(role: Role, sent: unknown[] = [], over: Routes = {}): Routes {
  return {
    ...signedIn(role),
    "GET /v1/tenants/t1/support-access": { body: { items: [] } },
    "GET /v1/tenants/t1/members": { body: { items: [] } },
    "GET /v1/tenants/t1/entitlements": { body: { tenant_id: "t1", plan: null, limits: {}, overrides: {}, usage: { members: 1, workspaces: 1, agents: 0, apps: [], meters: [] } } },
    "GET /v1/tenants/t1/security-policy": { body: stored },
    "PUT /v1/tenants/t1/security-policy": (body) => {
      sent.push(body);
      return { body: { ...stored, ...(body as object), version: 8 } };
    },
    "GET /v1/tenants/t1/sso": problem(404, "not-found", "not found"),
    ...over,
  };
}

const form = () => screen.findByRole("form", { name: "Security policy" });
const field = (f: HTMLElement, label: string) => within(f).getByLabelText(label) as HTMLInputElement;

describe("the security policy", () => {
  it("is sent whole, in seconds, keeping what was not touched", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/settings", routes("owner", sent));
    const f = await form();
    fireEvent.change(field(f, "Sign out after idle, in minutes"), { target: { value: "15" } });
    fireEvent.change(field(f, "IP allow-list"), { target: { value: "10.0.0.0/8, 192.0.2.7\n" } });
    fireEvent.click(within(f).getByRole("button", { name: "Save security policy" }));
    await screen.findByText("Security policy saved");
    expect(sent).toEqual([{ require_mfa: true, session_max_age: 3601, idle_timeout: 900, allowed_email_domains: ["acme.test"], ip_allowlist: ["10.0.0.0/8", "192.0.2.7"] }]);
  });

  it("leaves the IP allow-list to owners: an admin sends it back as it is", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/settings", routes("admin", sent));
    const f = await form();
    expect(field(f, "IP allow-list").readOnly).toBe(true);
    expect(f.textContent).toContain("Only owners change this.");
    fireEvent.change(field(f, "Sign out after idle, in minutes"), { target: { value: "15" } });
    fireEvent.click(within(f).getByRole("button", { name: "Save security policy" }));
    await screen.findByText("Security policy saved");
    expect(sent).toEqual([{ require_mfa: true, session_max_age: 3601, idle_timeout: 900, allowed_email_domains: ["acme.test"], ip_allowlist: ["10.0.0.0/8"] }]);
  });

  it("shows the server's reason for refusing an allow-list without the admin's own address, and keeps what was typed", async () => {
    renderPortal("/t/t1/settings", routes("owner", [], { "PUT /v1/tenants/t1/security-policy": problem(422, "invalid", "the IP allow-list must include your own address (198.51.100.4)") }));
    const f = await form();
    fireEvent.change(field(f, "IP allow-list"), { target: { value: "203.0.113.0/24" } });
    fireEvent.click(within(f).getByRole("button", { name: "Save security policy" }));
    expect((await within(f).findByRole("alert")).textContent).toContain("must include your own address (198.51.100.4)");
    expect(field(f, "IP allow-list").value).toBe("203.0.113.0/24");
  });
});

describe("a security policy someone else changes meanwhile", () => {
  const theirs = { ...stored, session_max_age: 7200, allowed_email_domains: ["acme.test", "acme.example"], version: 8 };
  /** A maturad that keeps the policy and refuses a version that is not the stored one. */
  function server() {
    const s = { now: stored as typeof theirs, sent: [] as object[] };
    const over: Routes = {
      "GET /v1/tenants/t1/security-policy": () => ({ body: s.now }),
      "PUT /v1/tenants/t1/security-policy": (body) => {
        s.sent.push(body as object);
        if (s.sent.length === 1) return problem(412, "precondition-failed", "the policy was changed");
        return { body: (s.now = { ...s.now, ...(body as object), version: s.now.version + 1 }) };
      },
    };
    return { s, over };
  }
  const save = (f: HTMLElement) => fireEvent.click(within(f).getByRole("button", { name: "Save security policy" }));

  it("keeps what was typed, says so, and saves it over the rest of their version", async () => {
    const { s, over } = server();
    renderPortal("/t/t1/settings", routes("owner", [], over));
    const f = await form();
    fireEvent.change(field(f, "IP allow-list"), { target: { value: "192.0.2.7" } });
    s.now = theirs;
    save(f);
    expect((await within(f).findByRole("alert")).textContent).toContain("Someone else changed this policy.");
    // what was left alone follows their version, so that saving does not undo it
    await waitFor(() => expect(field(f, "Longest sign-in, in minutes").value).toBe("120"));
    expect(f.isConnected).toBe(true);
    expect(field(f, "IP allow-list").value).toBe("192.0.2.7");
    save(f);
    await screen.findByText("Security policy saved");
    expect(s.sent[1]).toEqual({ require_mfa: true, session_max_age: 7200, idle_timeout: null, allowed_email_domains: ["acme.test", "acme.example"], ip_allowlist: ["192.0.2.7"] });
    expect(within(f).queryByRole("alert")).toBeNull();
  });

  it("loads their version when asked", async () => {
    const { s, over } = server();
    renderPortal("/t/t1/settings", routes("owner", [], over));
    const f = await form();
    fireEvent.change(field(f, "IP allow-list"), { target: { value: "192.0.2.7" } });
    s.now = theirs;
    save(f);
    fireEvent.click(await within(f).findByRole("button", { name: "Load their version" }));
    await waitFor(() => expect(field(f, "Longest sign-in, in minutes").value).toBe("120"));
    expect(field(f, "IP allow-list").value).toBe("10.0.0.0/8");
    expect(within(f).queryByRole("alert")).toBeNull();
  });

  it("is told of when the page reads it again, before anything is sent", async () => {
    const { s, over } = server();
    const { qc } = renderPortal("/t/t1/settings", routes("owner", [], over));
    const f = await form();
    fireEvent.change(field(f, "IP allow-list"), { target: { value: "192.0.2.7" } });
    s.now = theirs;
    await act(() => qc.invalidateQueries());
    expect((await within(f).findByRole("alert")).textContent).toContain("Someone else changed this policy.");
    expect(field(f, "IP allow-list").value).toBe("192.0.2.7");
  });

  it("is shown without a word while nothing was typed", async () => {
    const { s, over } = server();
    const { qc } = renderPortal("/t/t1/settings", routes("owner", [], over));
    await form();
    s.now = theirs;
    await act(() => qc.invalidateQueries());
    await waitFor(async () => expect(field(await form(), "Longest sign-in, in minutes").value).toBe("120"));
    expect(screen.queryByRole("alert")).toBeNull();
  });
});

describe("single sign-on only", () => {
  const section = () => screen.findByRole("region", { name: "Single sign-on only" });

  it("cannot be turned on without a connection", async () => {
    renderPortal("/t/t1/settings", routes("owner"));
    const s = await section();
    await waitFor(() => expect(s.textContent).toContain("Connect an identity provider first"));
    expect((within(s).getByRole("checkbox") as HTMLInputElement).disabled).toBe(true);
  });

  it("is an owner's switch, asked for confirmation", async () => {
    const sent: unknown[] = [];
    const { calls } = renderPortal(
      "/t/t1/settings",
      routes("owner", [], {
        "GET /v1/tenants/t1/sso": { body: connection },
        "PATCH /v1/tenants/t1/sso": (body) => {
          sent.push(body);
          return { body: { ...connection, sso_only: true, version: 4 } };
        },
      }),
    );
    const s = await section();
    fireEvent.click(await within(s).findByRole("checkbox", { name: "Require single sign-on" }));
    expect(calls).not.toContain("PATCH /v1/tenants/t1/sso");
    fireEvent.click(screen.getByRole("button", { name: "Require it" }));
    await screen.findByText("Single sign-on is now required");
    expect(sent).toEqual([{ sso_only: true }]);
  });

  it("is not offered to an admin", async () => {
    renderPortal("/t/t1/settings", routes("admin", [], { "GET /v1/tenants/t1/sso": { body: { ...connection, sso_only: true } } }));
    const s = await section();
    await waitFor(() => expect(s.textContent).toContain("Single sign-on is required"));
    expect(within(s).queryByRole("checkbox")).toBeNull();
  });
});

describe("an operator", () => {
  it("lifts an IP allow-list and leaves the rest of the policy as it was", async () => {
    const sent: unknown[] = [];
    renderPortal("/operator/tenants/t1", { ...routes("owner", sent), ...signedIn(null, true) });
    const s = await screen.findByRole("region", { name: "IP allow-list" });
    fireEvent.click(await within(s).findByRole("button", { name: "Lift IP allow-list" }));
    expect(sent).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Lift it" }));
    await within(s).findByText(/may connect from any address/);
    expect(sent).toEqual([{ require_mfa: true, session_max_age: 3601, idle_timeout: null, allowed_email_domains: ["acme.test"], ip_allowlist: [] }]);
  });
});
