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

describe("SAML metadata from a file", () => {
  const xml = '<EntityDescriptor entityID="https://idp.acme.test"/>';
  const connection = {
    tenant_id: "t1", alias: "t-acme", protocol: "saml", display_name: "Acme ADFS", sso_only: false, jit_provisioning: "on", default_tenant_role: "member", version: 3,
    config: { metadata_source: "file", metadata_sha256: "ab", metadata_uploaded_at: "2026-12-12T09:00:00Z" }, certificate_expires_at: "2028-03-04T12:00:00Z",
    idp_hint: "t-acme", redirect_uri: "https://kc.test/cb", metadata_url: "https://kc.test/cb/descriptor", has_client_secret: false,
  };
  const choose = (field: HTMLElement, content: string) => fireEvent.change(field, { target: { files: [new File([content], "metadata.xml", { type: "text/xml" })] } });
  const routes = (sent: unknown[], over: Routes = {}): Routes => ({
    ...signedIn("owner"),
    "GET /v1/tenants/t1/domains": { body: { items: [] } },
    "GET /v1/tenants/t1/sso": { body: connection },
    "PUT /v1/tenants/t1/sso": (body) => {
      sent.push(body);
      return { body: { ...connection, version: 4 } };
    },
    ...over,
  });

  it("connects a provider; a file too large is not sent", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/sso", routes(sent, {
      "GET /v1/tenants/t1/sso": problem(404, "not-found", "not found"),
      "POST /v1/tenants/t1/sso": (body) => {
        sent.push(body);
        return { status: 201, body: connection };
      },
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Connect an identity provider" }));
    const dialog = within(await screen.findByRole("dialog", { name: "Connect an identity provider" }));
    fireEvent.change(dialog.getByLabelText("Protocol"), { target: { value: "saml" } });
    fireEvent.change(dialog.getByLabelText("Name shown on the sign-in page"), { target: { value: "Acme ADFS" } });
    expect(dialog.getByRole("radio", { name: "Address" })).toHaveProperty("checked", true);
    fireEvent.click(dialog.getByRole("radio", { name: "File" }));
    expect(dialog.queryByLabelText("Identity provider metadata URL")).toBeNull();
    const connect = dialog.getByRole("button", { name: "Connect" });
    fireEvent.click(connect);
    expect((await dialog.findByRole("alert")).textContent).toContain("Choose the identity provider's metadata file");
    choose(dialog.getByLabelText("Metadata file"), xml + " ".repeat(256 * 1024));
    fireEvent.click(connect);
    expect((await dialog.findByRole("alert")).textContent).toContain("larger than 256 kB");
    // a file chosen before the address was picked instead is not kept unseen
    fireEvent.click(dialog.getByRole("radio", { name: "Address" }));
    fireEvent.click(dialog.getByRole("radio", { name: "File" }));
    fireEvent.click(connect);
    expect((await dialog.findByRole("alert")).textContent).toContain("Choose the identity provider's metadata file");
    choose(dialog.getByLabelText("Metadata file"), xml);
    fireEvent.click(connect);
    await screen.findByText("Identity provider connected");
    expect(sent).toEqual([{ protocol: "saml", display_name: "Acme ADFS", default_tenant_role: "member", metadata_xml: xml }]);
  });

  it("shows when it was uploaded and when the certificate expires; an edit without a new file sends none", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/sso", routes(sent));
    await screen.findByText(/^Metadata: uploaded on .*2026\. It is not read again by itself/);
    await screen.findByText(/signing certificate expires on .*2028/);
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = within(await screen.findByRole("dialog", { name: "Edit the identity provider" }));
    dialog.getByLabelText("Upload a new file");
    fireEvent.change(dialog.getByLabelText("Name shown on the sign-in page"), { target: { value: "Acme people" } });
    fireEvent.click(dialog.getByRole("button", { name: "Save" }));
    await screen.findByText("Identity provider saved");
    expect(sent).toEqual([{ protocol: "saml", display_name: "Acme people", default_tenant_role: "member" }]);
  });

  it("is replaced by a new file, or by an address", async () => {
    const sent: unknown[] = [];
    renderPortal("/t/t1/sso", routes(sent));
    const edit = async () => {
      fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
      return within(await screen.findByRole("dialog", { name: "Edit the identity provider" }));
    };
    let dialog = await edit();
    choose(dialog.getByLabelText("Upload a new file"), xml);
    fireEvent.click(dialog.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    dialog = await edit();
    fireEvent.click(dialog.getByRole("radio", { name: "Address" }));
    fireEvent.change(dialog.getByLabelText("Identity provider metadata URL"), { target: { value: "https://idp.acme.test/metadata" } });
    fireEvent.click(dialog.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[0]).toMatchObject({ metadata_xml: xml });
    expect(sent[1]).toEqual({ protocol: "saml", display_name: "Acme ADFS", default_tenant_role: "member", metadata_url: "https://idp.acme.test/metadata" });
  });
});

describe("roles from groups", () => {
  const connection = {
    tenant_id: "t1", alias: "t-acme", protocol: "oidc", display_name: "Acme Okta", sso_only: true, jit_provisioning: "on", default_tenant_role: "member", version: 3,
    config: { discovery_url: "https://acme.okta.com", client_id: "abc" } as Record<string, string>, idp_hint: "t-acme", redirect_uri: "https://kc.test/cb", has_client_secret: true,
  };
  const token = { id: "k1", tenant_id: "t1", name: "Okta", prefix: "sc_", created_at: "2026-01-01T00:00:00Z" };
  const page = async (over: object, tokens: object[] = [], sent: unknown[] = []) => {
    renderPortal("/t/t1/sso", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/domains": { body: { items: [] } },
      "GET /v1/tenants/t1/sso": { body: { ...connection, ...over } },
      "GET /v1/tenants/t1/scim/tokens": { body: { scim_base_url: "https://x/scim", items: tokens } },
      "PUT /v1/tenants/t1/sso": (body) => {
        sent.push(body);
        return { body: { ...connection, version: 4 } };
      },
      "PATCH /v1/tenants/t1/sso": { body: { ...connection, ...over, sign_in_groups: undefined, jit_provisioning: "off", version: 4 } },
    });
    await screen.findByRole("region", { name: "Roles from groups" });
  };
  const edit = async () => {
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    return within(await screen.findByRole("dialog", { name: "Edit the identity provider" }));
  };
  const label = "Groups claim or attribute";

  it("need single sign-on to be required", async () => {
    await page({ sso_only: false });
    const dialog = await edit();
    expect(dialog.getByLabelText(label)).toHaveProperty("disabled", true);
    dialog.getByText(/^Turn on Require single sign-on first/);
  });

  it("are not taken while directory sync is on; an expired token is none", async () => {
    await page({}, [token]);
    const dialog = await edit();
    await dialog.findByText("Directory sync is on, so groups come from there.");
    expect(dialog.getByLabelText(label)).toHaveProperty("disabled", true);
  });

  it("are set by the claim's name", async () => {
    const sent: unknown[] = [];
    await page({}, [{ ...token, expires_at: "2026-01-02T00:00:00Z" }], sent);
    screen.getByText(/^Not in use/);
    const dialog = await edit();
    dialog.getByText(/for example groups/);
    fireEvent.change(dialog.getByLabelText(label), { target: { value: " groups " } });
    fireEvent.click(dialog.getByRole("button", { name: "Save" }));
    await screen.findByText("Identity provider saved");
    expect(sent).toEqual([expect.objectContaining({ groups_claim: "groups" })]);
  });

  it("show what arrived, also after another setting changed; the claim can be taken out with directory sync on", async () => {
    const sent: unknown[] = [];
    const over = {
      config: { ...connection.config, groups_claim: "groups" },
      sign_in_groups: { people: 41, groups: [{ name: "Engineering", people: 12 }, { name: "Board", people: 1 }], more: true },
    };
    await page(over, [token], sent);
    const region = within(screen.getByRole("region", { name: "Roles from groups" }));
    region.getByText(/41 people have groups from their last sign-in/);
    const list = region.getByRole("list", { name: "Groups that arrived" });
    expect([...list.children].map((li) => li.textContent)).toEqual(["Engineering · 12 people", "Board · 1 person", "and others"]);
    expect(region.getByRole("link", { name: "Directory sync" }).getAttribute("href")).toContain("/t/t1/scim");
    const sw = screen.getByRole("switch", { name: "Create accounts at first sign-in" });
    fireEvent.click(sw);
    await waitFor(() => expect(sw.getAttribute("aria-checked")).toBe("false"));
    region.getByText(/41 people/);
    const dialog = await edit();
    await dialog.findByText("Directory sync is on, so groups come from there.");
    fireEvent.change(dialog.getByLabelText(label), { target: { value: "" } });
    fireEvent.click(dialog.getByRole("button", { name: "Save" }));
    await screen.findByText("Identity provider saved");
    expect(sent).toEqual([expect.objectContaining({ groups_claim: "" })]);
  });
});
