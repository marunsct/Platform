// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// What a link fills into the invitation dialog, the sign-up link dialog and the single sign-on form.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { prefill } from "../lib/prefill";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const field = (dialog: HTMLElement, label: string | RegExp) => within(dialog).getByLabelText(label) as HTMLInputElement;
const invitations: Routes = {
  ...signedIn("owner"),
  "GET /v1/tenants/t1/invitations": { body: { items: [] } },
  "GET /v1/tenants/t1/signup-links": { body: { allowed: true, unverified_allowed: false, max_uses: 100, items: [] } },
  "GET /v1/tenants/t1/apps": { body: { items: [] } },
};

describe("what a form takes from a link", () => {
  it("reads only its own names, none of them a secret, and never the owner role", () => {
    expect(prefill("sso", { name: "Acme", client_secret: "s", secret: "s", token: "t" }).values).toEqual({ display_name: "Acme" });
    expect(prefill("invite", { email: " a@acme.test ", role: "owner", password: "p" }).values).toEqual({ email: "a@acme.test" });
    expect(prefill("signup", { expires_in: "2592000", max_uses: "ten", domain: "acme.test" }).values).toEqual({ expiry: "30d", domains: "acme.test" });
  });
});

describe("a link", () => {
  it("opens the invitation dialog filled in, sends nothing, and leaves the address on closing", async () => {
    const view = renderPortal("/t/t1/invitations?invite=true&email=ben%40acme.test&tenant_role=admin&client_secret=x", invitations);
    const dialog = await screen.findByRole("dialog", { name: "Invite someone" });
    expect(field(dialog, "Email").value).toBe("ben@acme.test");
    expect(field(dialog, "Organisation role").value).toBe("admin");
    fireEvent.change(field(dialog, "Email"), { target: { value: "mia@acme.test" } });
    expect(field(dialog, "Email").value).toBe("mia@acme.test");
    expect(view.calls.filter((c) => c.startsWith("POST"))).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(view.router.state.location.search).not.toHaveProperty("email"));
  });

  it("opens the sign-up link dialog filled in", async () => {
    const view = renderPortal("/t/t1/invitations?signup=true&label=Demo&max_uses=5&domains=acme.test&expiry=30d", invitations);
    const dialog = await screen.findByRole("dialog", { name: "New sign-up link" });
    expect(field(dialog, "Label").value).toBe("Demo");
    expect(field(dialog, "How many people").value).toBe("5");
    expect(field(dialog, "Expires").value).toBe("30d");
    expect(field(dialog, "Domains").value).toBe("acme.test");
    expect(view.calls.filter((c) => c.startsWith("POST"))).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(view.router.state.location.search).toEqual({}));
    expect(screen.queryByRole("dialog", { name: "New sign-up link" })).toBeNull();
  });

  const sso: Routes = {
    ...signedIn("owner"),
    "GET /v1/tenants/t1/domains": { body: { items: [] } },
    "GET /v1/tenants/t1/sso": problem(404, "not-found", "not found"),
  };

  it("opens the single sign-on form filled in, with the secret left for the person", async () => {
    const view = renderPortal("/t/t1/sso?connect=true&display_name=Acme+Okta&discovery_url=https%3A%2F%2Fid.acme.test&client_id=12345&client_secret=leak", sso);
    const dialog = await screen.findByRole("dialog", { name: "Connect an identity provider" });
    expect(field(dialog, "Name shown on the sign-in page").value).toBe("Acme Okta");
    expect(field(dialog, "Issuer URL").value).toBe("https://id.acme.test");
    expect(field(dialog, "Client ID").value).toBe("12345");
    expect(field(dialog, "Client secret").value).toBe("");
    await waitFor(() => expect(view.router.state.location.search).not.toHaveProperty("connect"));
    expect(view.router.state.location.search).not.toHaveProperty("client_id");
  });

  it("does not open the single sign-on form for an admin", async () => {
    const view = renderPortal("/t/t1/sso?connect=true&display_name=Acme", { ...sso, ...signedIn("admin") });
    await screen.findByText("Not connected");
    await waitFor(() => expect(view.router.state.location.search).not.toHaveProperty("connect"));
    expect(screen.queryByRole("dialog", { name: "Connect an identity provider" })).toBeNull();
  });
});
