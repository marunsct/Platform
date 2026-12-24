// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Inviting several people at once: one request, and what became of each address.
import { fireEvent, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { invitationsRoute, renderPortal, signedIn, type Routes } from "../test/harness";

const collection = (id: string, name: string) => ({ id, tenant_id: "t1", name, description: "", items: [], on_join: false, people: 0, state: "ready", version: 1 });
const routes = (over: Routes = {}): Routes => ({
  ...signedIn("owner"),
  "GET /v1/tenants/t1/invitations": invitationsRoute([]),
  "GET /v1/tenants/t1/apps": { body: { items: [{ app: "notes", status: "enabled" }] } },
  "GET /v1/apps": { body: { items: [{ id: "a1", slug: "notes", name: "Notes", status: "active", version: 1, manifest: { slug: "notes", name: "Notes" } }] } },
  "GET /v1/apps/notes/roles": { body: { items: [{ name: "reader", permissions: [] }] } },
  "GET /v1/tenants/t1/role-collections": { body: { items: [collection("c1", 'Sales "EU"'), collection("c2", "Dev; Ops")] } },
  "GET /v1/tenants/t1/signup-links": { body: { items: [] } },
  ...over,
});
const open = async () => within(await screen.findByRole("dialog", { name: "Invite someone" }));
const type = (d: ReturnType<typeof within>, text: string) => fireEvent.change(d.getByLabelText("Email"), { target: { value: text } });
const send = (d: ReturnType<typeof within>, name: string) => fireEvent.click(d.getByRole("button", { name }));

describe("inviting several people", () => {
  it("sends them as one CSV and shows each address with its link or its refusal", async () => {
    let csv: unknown;
    let kind: string | null = null;
    const { calls } = renderPortal("/t/t1/invitations?invite=true", routes({
      "POST /v1/tenants/t1/invitations:bulk": (body, _q, headers) => {
        csv = body;
        kind = headers.get("Content-Type");
        return {
          body: {
            invited: 2,
            failed: 1,
            results: [
              { row: 2, email: "bob@acme.test", status: "invited", id: "i1", accept_url: "http://m.test/a?token=1" },
              { row: 3, email: "cy@acme.test", status: "invited", id: "i2", accept_url: "http://m.test/a?token=2" },
              { row: 4, email: "not-an-address", status: "error", error: "email is not an address" },
            ],
          },
        };
      },
    }));
    const d = await open();
    fireEvent.change(await d.findByLabelText("Role in Notes"), { target: { value: "reader" } });
    type(d, "bob@acme.test, cy@acme.test\nnot-an-address BOB@acme.test");
    send(d, "Send 3 invitations");
    const results = await screen.findByRole("dialog", { name: "2 of 3 invited" });
    expect(kind).toBe("text/csv");
    expect(csv).toBe('email,tenant_role,app_roles,collections\r\n"bob@acme.test","member","notes:reader",""\r\n"cy@acme.test","member","notes:reader",""\r\n"not-an-address","member","notes:reader",""\r\n');
    expect(within(results).getByLabelText("Link for bob@acme.test")).toHaveProperty("value", "http://m.test/a?token=1");
    expect(within(results).getByLabelText("Link for cy@acme.test")).toHaveProperty("value", "http://m.test/a?token=2");
    expect(within(results).getByRole("list", { name: "Not invited" }).textContent).toContain("not-an-address: Email is not an address.");
    expect(within(results).queryByRole("button", { name: "Close" })).toBeNull(); // the links are shown only now
    expect(calls.some((c) => c === "POST /v1/tenants/t1/invitations")).toBe(false);
    fireEvent.click(within(results).getByRole("button", { name: "Done" }));
    expect(screen.queryByLabelText("Link for bob@acme.test")).toBeNull();
  });

  it("names the collections, and refuses one whose name a list of names cannot hold", async () => {
    let csv: unknown;
    const { calls } = renderPortal("/t/t1/invitations?invite=true", routes({
      "POST /v1/tenants/t1/invitations:bulk": (body) => {
        csv = body;
        return { body: { invited: 0, failed: 0, results: [] } };
      },
    }));
    const d = await open();
    const box = await d.findByRole("combobox", { name: /collection/i });
    const choose = async (name: string) => {
      fireEvent.click(box);
      fireEvent.click(await d.findByRole("option", { name: new RegExp(name) }));
    };
    await choose("Dev; Ops");
    type(d, "a@acme.test b@acme.test");
    send(d, "Send 2 invitations");
    expect((await d.findByRole("alert")).textContent).toContain("Dev; Ops");
    expect(calls.some((c) => c.includes(":bulk"))).toBe(false);
    fireEvent.click(d.getByRole("button", { name: /Remove Dev; Ops/ }));
    await choose("Sales");
    send(d, "Send 2 invitations");
    await screen.findByRole("dialog", { name: /invited$/ });
    expect(csv).toContain('"a@acme.test","member","","Sales ""EU"""');
  });

  it("sends one address as before", async () => {
    const { calls } = renderPortal("/t/t1/invitations?invite=true", routes({
      "POST /v1/tenants/t1/invitations": { status: 201, body: { id: "i1", tenant_id: "t1", email: "bob@acme.test", tenant_role: "member", app_roles: [], state: "pending", sent_count: 1, accept_url: "http://m.test/a?token=1" } },
    }));
    const d = await open();
    type(d, " bob@acme.test ");
    send(d, "Send invitation");
    expect(await screen.findByLabelText("Invitation link")).toHaveProperty("value", "http://m.test/a?token=1");
    expect(calls.some((c) => c.includes(":bulk"))).toBe(false);
  });

  it.each([
    [true, "Invitation sent", /We are emailing bob@acme\.test/],
    [false, "Invitation made", /sends no email.*Send bob@acme\.test this link yourself/],
    [undefined, "Invitation sent", /If email is not set up/],
  ])("says who passes the link on when maturad says about mail: %s", async (mail, title, words) => {
    const inv = { id: "i1", tenant_id: "t1", email: "bob@acme.test", tenant_role: "member", app_roles: [], state: "pending", sent_count: 1, created_at: "2026-01-01T00:00:00Z", expires_at: "2027-01-01T00:00:00Z", accept_url: "http://m.test/a?token=1" };
    renderPortal("/t/t1/invitations?invite=true", routes({ "POST /v1/tenants/t1/invitations": { body: inv } }), {}, { config: { auth: "dev", issuer: "", client_id: "", mail } });
    const d = await open();
    type(d, "bob@acme.test");
    send(d, "Send invitation");
    const sent = await screen.findByRole("dialog", { name: title });
    expect(sent.textContent).toMatch(words);
  });
});
