// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { problem, renderPortal, signedIn, type Reply, type Role, type Routes } from "../test/harness";

const setup = {
  redirect_uri: "https://id.test/realms/matura/broker/t-acme/endpoint", entity_id: "https://id.test/realms/matura", idp_hint: "t-acme",
  scim_base_url: "https://matura.test/scim/v2/tenants/t1", domains: ["acme.test", "acme.example"],
};
const saml = {
  tenant_id: "t1", alias: "t-acme", protocol: "saml", display_name: "Acme ADFS", sso_only: false, jit_provisioning: "on", default_tenant_role: "member", version: 3,
  config: { metadata_url: "https://idp.test/metadata", email_attribute: "mail", first_name_attribute: "firstName", last_name_attribute: "sn" },
  idp_hint: "t-acme", redirect_uri: "https://id.test/connected", entity_id: "https://id.test/entity", metadata_url: "https://id.test/connected/descriptor", has_client_secret: false,
};
const oidc = { ...saml, protocol: "oidc", entity_id: undefined, metadata_url: undefined, has_client_secret: true, config: { discovery_url: "https://login.test", client_id: "abc" } };
const none = problem(404, "not-found", "not found");

const open = async (sso: Reply, over: Routes = {}, role: Role = "owner") => {
  const view = renderPortal("/t/t1/sso", {
    ...signedIn(role),
    "GET /v1/tenants/t1/domains": { body: { items: [] } },
    "GET /v1/tenants/t1/sso": sso,
    "GET /v1/tenants/t1/sso/setup": { body: setup },
    ...over,
  });
  const button = await screen.findByRole("button", { name: "Set-up steps" });
  expect(view.calls.some((c) => c.endsWith("/sso/setup"))).toBe(false); // asked for when it is opened
  fireEvent.click(button);
  const dialog = within(await screen.findByRole("dialog", { name: "Set up single sign-on" }));
  const message = async () => ((await dialog.findByLabelText("Message for your IT administrator")) as HTMLTextAreaElement).value;
  return { ...view, dialog, message };
};
afterEach(() => void Reflect.deleteProperty(navigator, "clipboard"));

describe("the set-up steps", () => {
  it("show the organisation's values before anything is connected, and the message holds the same", async () => {
    const { dialog, message } = await open(none);
    const text = await message();
    for (const value of [setup.entity_id, setup.redirect_uri]) {
      dialog.getByText(value);
      expect(text).toContain(value);
    }
    expect(text).toContain("for Acme");
    expect(text).toContain("email, firstName, lastName");
    expect(text).toContain("acme.test, acme.example");
    expect(text).toContain(setup.scim_base_url);
    expect(text).toMatch(/Send me back the metadata file\. It holds no secret\./);
    dialog.getByText("&kc_idp_hint=t-acme");
  });

  it("ask for the client secret by another way than mail, for OpenID Connect", async () => {
    const { dialog, message } = await open(none);
    fireEvent.click(await dialog.findByRole("tab", { name: "OpenID Connect" }));
    const text = await message();
    expect(text).toContain(setup.redirect_uri);
    expect(text).not.toContain("Entity ID");
    expect(text).not.toContain("metadata file");
    expect(text).toMatch(/the client secret by a way you trust, not by mail/);
  });

  it("copy the message", async () => {
    const writeText = vi.fn(async (_: string) => {});
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    const { dialog, message } = await open(none);
    const text = await message();
    fireEvent.click(dialog.getByRole("button", { name: "Copy the message" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(text));
  });

  it("lead an owner to the form: SAML with a file, OpenID Connect with its fields", async () => {
    const { dialog } = await open(none);
    fireEvent.click(await dialog.findByRole("button", { name: "Upload the metadata file" }));
    const form = within(await screen.findByRole("dialog", { name: "Connect an identity provider" }));
    expect((form.getByLabelText("Protocol") as HTMLSelectElement).value).toBe("saml");
    form.getByLabelText("Metadata file");
    expect(screen.queryByRole("dialog", { name: "Set up single sign-on" })).toBeNull();
    fireEvent.click(form.getByRole("button", { name: "Cancel" }));

    fireEvent.click(screen.getByRole("button", { name: "Set-up steps" }));
    const again = within(await screen.findByRole("dialog", { name: "Set up single sign-on" }));
    fireEvent.click(await again.findByRole("tab", { name: "OpenID Connect" }));
    fireEvent.click(again.getByRole("button", { name: "Enter the client's values" }));
    const second = within(await screen.findByRole("dialog", { name: "Connect an identity provider" }));
    expect((second.getByLabelText("Protocol") as HTMLSelectElement).value).toBe("oidc");
    second.getByLabelText("Client secret");
  });

  it("are for admins too, who cannot connect", async () => {
    const { dialog } = await open(none, {}, "admin");
    await dialog.findByText(/An owner connects/);
    expect(dialog.queryByRole("button", { name: "Upload the metadata file" })).toBeNull();
  });

  it("say when no domain is verified", async () => {
    const { dialog, message } = await open(none, { "GET /v1/tenants/t1/sso/setup": { body: { ...setup, domains: [] } } });
    await dialog.findByText(/No domain is verified yet/);
    expect(await message()).not.toContain("Only people with an address in");
  });

  it("follow the connection: its protocol, its attribute names and its metadata", async () => {
    const { dialog, message } = await open({ body: saml }, { "GET /v1/tenants/t1/sso/setup": { body: { ...setup, sp_metadata_url: "https://id.test/descriptor" } } });
    const text = await message();
    expect(dialog.queryByRole("tab")).toBeNull();
    expect(text).toContain("mail, firstName, sn");
    expect(text).toContain("https://id.test/descriptor");
    expect(dialog.queryByRole("button", { name: "Upload the metadata file" })).toBeNull();
    dialog.getByText(/Done: Acme ADFS is connected/);
  });

  it("use the connection's own values where maturad does not have them yet", async () => {
    const { message } = await open({ body: oidc }, { "GET /v1/tenants/t1/sso/setup": none });
    const text = await message();
    expect(text).toContain(oidc.redirect_uri);
    expect(text).not.toContain("undefined");
    expect(text).not.toContain("SCIM");
  });

  it("say why there are none", async () => {
    const { dialog } = await open(none, { "GET /v1/tenants/t1/sso/setup": problem(503, "keycloak-not-configured", "This needs Keycloak's admin API.") });
    await dialog.findByText(/This needs Keycloak's admin API/);
  });
});
