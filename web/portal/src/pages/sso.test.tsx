// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const domain = { domain: "acme.test", verified: false, verified_at: null, record_name: "_matura-challenge.acme.test", record_value: "matura-verification=x" };

describe("checking a domain", () => {
  it("treats domain-not-verified as 'not yet' and shows the new last error", async () => {
    let lastError = "old error";
    renderPortal("/t/t1/sso", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/domains": () => ({ body: { items: [{ ...domain, last_error: lastError }] } }),
      "POST /v1/tenants/t1/domains/acme.test:verify": () => {
        lastError = "no TXT record found";
        return problem(422, "domain-not-verified", "no TXT record at _matura-challenge.acme.test");
      },
    });
    await screen.findByText("old error");
    fireEvent.click(screen.getByRole("button", { name: "Check now" }));
    await screen.findByText("acme.test is not verified yet");
    await screen.findByText("no TXT record found");
    expect(screen.queryByText("Couldn't check the domain")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("still reports other failures as errors", async () => {
    renderPortal("/t/t1/sso", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/domains": { body: { items: [domain] } },
      "POST /v1/tenants/t1/domains/acme.test:verify": problem(500, "internal", "something broke"),
    });
    fireEvent.click(await screen.findByRole("button", { name: "Check now" }));
    await screen.findByText("Couldn't check the domain");
    await screen.findByText("something broke");
  });
});

describe("the identity provider", () => {
  const routes = (role: "owner" | "admin") => ({
    ...signedIn(role),
    "GET /v1/tenants/t1/domains": { body: { items: [] } },
    "GET /v1/tenants/t1/sso": problem(404, "not-found", "not found"),
  });

  it("can be connected by an owner", async () => {
    renderPortal("/t/t1/sso", routes("owner"));
    await screen.findByRole("button", { name: "Connect an identity provider" });
    expect(screen.queryByText(/Only owners can connect/)).toBeNull();
  });

  it("is not offered to an admin, who still manages domains", async () => {
    renderPortal("/t/t1/sso", routes("admin"));
    await screen.findByText("Not connected");
    await screen.findByText(/Only owners can connect/);
    await screen.findByRole("button", { name: "Add domain" });
    expect(screen.queryByRole("button", { name: "Connect an identity provider" })).toBeNull();
  });
});

describe("removing a domain", () => {
  const verified = { domain: "acme.com", verified: true, verified_at: "2026-01-01T00:00:00Z", record_name: "_matura-challenge.acme.com", record_value: "v", last_error: null };
  const pending = { ...verified, domain: "typo.test", verified: false, verified_at: null };

  it.each([
    ["owner", 2],
    ["admin", 1],
  ] as const)("is offered to an %s for %i of a verified and an unverified one", async (role, n) => {
    renderPortal("/t/t1/sso", {
      ...signedIn(role),
      "GET /v1/tenants/t1/domains": { body: { items: [verified, pending] } },
      "GET /v1/tenants/t1/sso": problem(404, "not-found", "not found"),
    });
    await screen.findByText("acme.com");
    await waitFor(() => expect(screen.getAllByRole("button", { name: "Remove" })).toHaveLength(n));
  });
});

describe("a refusal", () => {
  const verified = { ...domain, verified: true, verified_at: "2026-01-01T00:00:00Z", last_error: null };
  const connection = { tenant_id: "t1", alias: "t-acme", protocol: "oidc", display_name: "Acme Okta", sso_only: false, default_tenant_role: "member", version: 3, config: {}, idp_hint: "t-acme", redirect_uri: "https://kc.test/cb", has_client_secret: true };

  it.each([
    ["Remove", "Remove acme.test?"],
    ["Disconnect", "Disconnect the identity provider?"],
  ])("to %s is told in the dialog that asked", async (button, title) => {
    renderPortal("/t/t1/sso", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/domains": { body: { items: [verified] } },
      "GET /v1/tenants/t1/sso": { body: connection },
      "DELETE /v1/tenants/t1/domains/acme.test": problem(409, "conflict", "single sign-on is required"),
      "DELETE /v1/tenants/t1/sso": problem(409, "conflict", "single sign-on is required"),
    });
    fireEvent.click(await screen.findByRole("button", { name: button }));
    const dialog = within(screen.getByText(title).closest("dialog")!);
    fireEvent.click(dialog.getByRole("button", { name: button }));
    expect((await dialog.findByRole("alert")).textContent).toContain("single sign-on is required");
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    fireEvent.click(dialog.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: button }));
    expect(screen.queryByRole("alert")).toBeNull();
  });
});

describe("a connection", () => {
  const connection = {
    tenant_id: "t1", alias: "t-acme", protocol: "oidc", display_name: "Acme Okta", sso_only: true, jit_provisioning: "on", default_tenant_role: "member", version: 3,
    config: { discovery_url: "https://acme.okta.com", client_id: "abc" }, idp_hint: "t-acme", redirect_uri: "https://kc.test/cb", has_client_secret: true,
  };
  const routes = (role: "owner" | "admin", over: Routes = {}): Routes => ({
    ...signedIn(role),
    "GET /v1/tenants/t1/domains": { body: { items: [] } },
    "GET /v1/tenants/t1/sso": { body: connection },
    ...over,
  });

  it("is edited in place: the protocol stays, and an empty secret is not sent", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/sso", routes("owner", {
      "PUT /v1/tenants/t1/sso": (body, _q, headers) => {
        sent.push(body, headers.get("If-Match"));
        return { body: { ...connection, version: 4 } };
      },
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    const dialog = within(await screen.findByRole("dialog", { name: "Edit the identity provider" }));
    expect(dialog.queryByLabelText("Protocol")).toBeNull();
    expect(dialog.getByLabelText("Issuer URL")).toHaveProperty("value", "https://acme.okta.com");
    expect(dialog.getByLabelText("Client secret")).toHaveProperty("value", "");
    dialog.getByText(/Leave empty to keep the current secret/);
    fireEvent.change(dialog.getByLabelText("Client ID"), { target: { value: "def" } });
    fireEvent.click(dialog.getByRole("button", { name: "Save" }));
    await screen.findByText("Identity provider saved");
    expect(sent).toEqual([{ protocol: "oidc", display_name: "Acme Okta", default_tenant_role: "member", discovery_url: "https://acme.okta.com", client_id: "def" }, '"3"']);
  });

  it("sends a new secret, and says so when someone else changed the connection meanwhile", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/sso", routes("owner", {
      "PUT /v1/tenants/t1/sso": (body) => {
        sent.push(body);
        return problem(412, "version-mismatch", "the record changed");
      },
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    const dialog = within(await screen.findByRole("dialog", { name: "Edit the identity provider" }));
    fireEvent.change(dialog.getByLabelText("Client secret"), { target: { value: "s3cret" } });
    fireEvent.click(dialog.getByRole("button", { name: "Save" }));
    expect((await dialog.findByRole("alert")).textContent).toContain("Someone else changed");
    expect(sent[0]).toMatchObject({ client_secret: "s3cret" });
  });

  it("makes accounts at first sign-in or not, as an owner says", async () => {
    let now = connection;
    const sent: unknown[] = [];
    renderPortal("/t/t1/sso", routes("owner", {
      "GET /v1/tenants/t1/sso": () => ({ body: now }),
      "PATCH /v1/tenants/t1/sso": (body, _q, headers) => {
        sent.push(body, headers.get("If-Match"));
        now = { ...now, jit_provisioning: "off", version: 4 };
        return { body: now };
      },
    }));
    const sw = await screen.findByRole("switch", { name: "Create accounts at first sign-in" });
    expect(sw.getAttribute("aria-checked")).toBe("true");
    fireEvent.click(sw);
    await waitFor(() => expect(sw.getAttribute("aria-checked")).toBe("false"));
    await waitFor(() => expect(sent).toEqual([{ jit_provisioning: "off" }, '"3"']));
  });

  it("is read by an admin, who changes nothing", async () => {
    renderPortal("/t/t1/sso", routes("admin"));
    await screen.findByText("Acme Okta");
    expect(screen.queryByRole("button", { name: "Edit" })).toBeNull();
    expect(screen.queryByRole("switch", { name: "Create accounts at first sign-in" })).toBeNull();
  });
});
