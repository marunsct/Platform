// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// The operator area's apps: the list, registering and updating from a pasted manifest, secrets and webhooks, and an
// app that asks for no database.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const notes = { id: "a1", slug: "notes", name: "Notes", client_id: "notes", status: "active", version: 1, manifest: { slug: "notes", name: "Notes", default_role: "viewer", tenancy: { modes: ["shared"] }, permissions: [{ name: "doc.read" }] } };
// no database "main": every field of tenancy is absent
const reports = { id: "a2", slug: "reports", name: "Reports", client_id: "reports", status: "active", version: 2, manifest: { slug: "reports", name: "Reports", default_role: "viewer", tenancy: { workspace_scoped: false }, services: [{ name: "warehouse", kind: "postgres", modes: ["schema"] }] } };

const secretRow = { id: "s1", client_id: "notes", label: "ci", created_at: "2026-01-01T00:00:00Z", last_used_at: null, revoked_at: null };
const hook = { id: "h1", url: "https://notes.test/events", status: "failed", delivered: 4, dropped: 1, next_attempt_at: "2026-01-01T00:00:00Z", last_error: "503", failed_at: "2026-01-02T00:00:00Z", failed_reason: "nothing has been delivered" };

function routes(over: Routes = {}): Routes {
  return {
    ...signedIn(null, true),
    "GET /v1/apps": { body: { items: [notes, reports] } },
    "GET /admin/v1/stats": { body: { tenants: { total: 1 }, users: { total: 1 }, apps: { total: 2, items: [{ app: "notes", status: "active", tenants: 3 }, { app: "reports", status: "active", tenants: 0 }] } } },
    "GET /v1/apps/notes/roles": { body: { items: [] } },
    "GET /v1/apps/reports/roles": { body: { items: [] } },
    "GET /admin/v1/tenants": { body: { items: [{ id: "t9", slug: "acme", name: "Acme", status: "active" }] } },
    "GET /admin/v1/apps/notes/secrets": { body: { items: [secretRow] } },
    "GET /admin/v1/apps/notes/webhooks": { body: { items: [] } },
    "GET /admin/v1/apps/reports/secrets": { body: { items: [] } },
    "GET /admin/v1/apps/reports/webhooks": { body: { items: [] } },
    ...over,
  };
}

const press = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
const paste = (text: string) => fireEvent.change(screen.getByLabelText("Manifest"), { target: { value: text } });
const result = (over: Record<string, unknown>) => ({ app: notes, changed: true, created: false, dry_run: true, changes: [], roles: [], ...over });

describe("the apps list", () => {
  it("shows how many tenants use each app, and the app's page names them", async () => {
    const { calls } = renderPortal("/operator/apps", routes());
    const row = (await screen.findByRole("link", { name: "Notes" })).closest("tr")!;
    await within(row).findByText("3");
    fireEvent.click(screen.getByRole("link", { name: "Notes" }));
    const using = await screen.findByRole("region", { name: "Organisations using it" });
    await within(using).findByRole("link", { name: "Acme" });
    expect(calls).toContain("GET /admin/v1/tenants?app=notes");
  });

  it("shows an app that asks for no main database", async () => {
    renderPortal("/operator/apps/reports", routes());
    await screen.findByRole("heading", { level: 1, name: "Reports" });
    screen.getByText("warehouse (schema)");
    await screen.findByText("No secrets");
  });

  it("an app without a main database has no placement on the tenant's pages", async () => {
    renderPortal("/t/t1/apps", {
      ...signedIn("owner"),
      "GET /v1/apps": { body: { items: [reports] } },
      "GET /v1/tenants/t1/apps": { body: { items: [{ tenant_id: "t1", app_id: "a2", app: "reports", status: "enabled", version: 1 }] } },
      "GET /v1/tenants/t1/grants": { body: { items: [] } },
      "GET /v1/tenants/t1/members": { body: { items: [] } },
      "GET /v1/tenants/t1/workspaces": { body: { items: [] } },
    });
    await screen.findByText("Reports");
    await screen.findByText("enabled");
    expect(screen.getByRole("main").textContent).not.toMatch(/undefined|·/);
  });
});

describe("an app's manifest", () => {
  it("is previewed first, and exactly what was previewed is applied", async () => {
    const sent: { body: unknown }[] = [];
    let applied = false;
    const { calls } = renderPortal(
      "/operator/apps/notes",
      routes({
        "PUT /admin/v1/apps/notes": (body) => {
          sent.push({ body });
          const dry = sent.length < 3; // two previews, then the apply
          applied = !dry;
          return { body: result({ dry_run: dry, changes: [{ path: "name", action: "changed", before: "Notes", after: "Notes 2" }], roles: [{ name: "viewer", action: "kept", permissions: ["doc.read"] }] }) };
        },
      }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Update from manifest" }));
    paste("{ not json");
    press("Preview changes");
    expect((await screen.findByRole("alert")).textContent).toContain("not JSON");
    expect(sent).toEqual([]);

    paste('{"slug":"notes","name":"Notes 2"}');
    press("Preview changes");
    const preview = await screen.findByRole("region", { name: "What will change" });
    within(preview).getByRole("row", { name: /name changed Notes Notes 2/ });
    expect(within(preview).getByRole("list", { name: "Roles" }).textContent).toContain("edited in Matura");
    expect(applied).toBe(false);
    // editing the text drops the preview
    paste('{"slug":"notes","name":"Notes 3"}');
    expect(screen.queryByRole("button", { name: "Apply changes" })).toBeNull();
    press("Preview changes");
    fireEvent.click(await screen.findByRole("button", { name: "Apply changes" }));
    await screen.findByText("Notes updated");
    expect(sent.map((s) => s.body)).toEqual([{ slug: "notes", name: "Notes 2" }, { slug: "notes", name: "Notes 3" }, { slug: "notes", name: "Notes 3" }]);
    expect(calls.filter((c) => c.startsWith("PUT "))).toEqual(["PUT /admin/v1/apps/notes?dry_run=true", "PUT /admin/v1/apps/notes?dry_run=true", "PUT /admin/v1/apps/notes"]);
  });

  it("starts from the stored manifest when asked to", async () => {
    renderPortal("/operator/apps/notes", routes());
    fireEvent.click(await screen.findByRole("button", { name: "Update from manifest" }));
    fireEvent.click(screen.getByRole("button", { name: "Start from the stored manifest" }));
    expect(JSON.parse((screen.getByLabelText("Manifest") as HTMLTextAreaElement).value)).toEqual(notes.manifest);
    expect(screen.queryByRole("button", { name: "Start from the stored manifest" })).toBeNull();
  });

  it("says what the app holds and who deletes it, and that a changed map is approved again", async () => {
    const data = { version: 1, services: { main: { delete: { by: "matura" }, tables: [{ name: "public.note" }, { name: "public.notebook" }] } }, outside: [{ what: "Traces", who: "customer" }] };
    renderPortal(
      "/operator/apps/notes",
      routes({
        "PUT /admin/v1/apps/notes": {
          body: result({ app: { ...notes, manifest: { ...notes.manifest, data } }, changes: [{ path: "data.services.main", action: "changed", effect: "deletion", before: "sha256:aa", after: "sha256:bb" }] }),
        },
      }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Update from manifest" }));
    paste('{"slug":"notes"}');
    press("Preview changes");
    const held = within(await screen.findByRole("region", { name: "What this app holds" }));
    expect(held.getByText(/2 tables; Matura deletes them/)).toBeTruthy();
    expect(held.getByText(/1 thing it holds outside/)).toBeTruthy();
    expect(held.getByText("changes what Matura deletes or checks")).toBeTruthy();
    expect(held.getByText(/approves a changed map again/)).toBeTruthy();
  });

  it("marks a change of the integration profile, and says what the profile guarantees", async () => {
    renderPortal(
      "/operator/apps/notes",
      routes({
        "PUT /admin/v1/apps/notes": {
          body: result({ app: { ...notes, manifest: { ...notes.manifest, integration: { profile: "gateway" } } }, changes: [{ path: "integration.profile", action: "added", effect: "integration", after: "gateway" }] }),
        },
      }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Update from manifest" }));
    paste('{"slug":"notes"}');
    press("Preview changes");
    const line = within(await screen.findByRole("region", { name: "How this app joins Matura" }));
    expect(line.getByText(/Matura does not check this; your own proxy must/)).toBeTruthy();
    expect(line.getByText(/Protected at the door only/)).toBeTruthy();
    expect(line.getByText("changes what people are told")).toBeTruthy();
  });

  it("marks a change of the token claims and of the sign-out address", async () => {
    renderPortal(
      "/operator/apps/notes",
      routes({
        "PUT /admin/v1/apps/notes": {
          body: result({
            changes: [
              { path: "auth.claims.permissions", action: "added", effect: "claims", after: "permissions" },
              { path: "auth.backchannel_logout_uri", action: "added", effect: "logout", after: "https://notes.test/out" },
            ],
          }),
        },
      }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Update from manifest" }));
    paste('{"slug":"notes"}');
    press("Preview changes");
    const line = within(await screen.findByRole("region", { name: "Token claims and sign-out" }));
    expect(line.getByText(/auth.claims.permissions/)).toBeTruthy();
    expect(line.getByText("https://notes.test/out")).toBeTruthy();
  });

  it("shows the profile on the app's page", async () => {
    const declared = { ...notes, manifest: { ...notes.manifest, integration: { profile: "oidc" }, events: { webhook_url: "https://notes.test/events" } } };
    renderPortal("/operator/apps/notes", routes({ "GET /v1/apps": { body: { items: [declared, reports] } } }));
    expect((await screen.findByText("Standard sign-in")).closest("dd, div")?.textContent).toContain("Protected at the door only");
    expect(screen.getByText("https://notes.test/events")).toBeTruthy();
  });

  it("says what happens to the webhook endpoint, and shows its secret once after applying", async () => {
    const sent: string[] = [];
    renderPortal(
      "/operator/apps/notes",
      routes({
        "PUT /admin/v1/apps/notes": () => {
          const dry = sent.push("put") < 2;
          return {
            body: result({
              changed: true,
              dry_run: dry,
              changes: [{ path: "events.webhook_url", action: "added", effect: "webhook", after: "https://notes.test/events" }],
              webhook: { state: "created", url: "https://notes.test/events", ...(dry ? {} : { id: "h9", secret: "whsec_manifest" }) },
            }),
          };
        },
      }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Update from manifest" }));
    paste('{"slug":"notes"}');
    press("Preview changes");
    expect((await screen.findByRole("region", { name: "Webhook endpoint" })).textContent).toContain("signing secret is shown once");
    press("Apply changes");
    const secret = await screen.findByLabelText("Signing secret");
    expect(secret).toHaveProperty("value", "whsec_manifest");
    press("I have copied it");
    await waitFor(() => expect(screen.queryByDisplayValue("whsec_manifest")).toBeNull());
  });

  it("says that a removed webhook address deletes nothing", async () => {
    renderPortal(
      "/operator/apps/notes",
      routes({
        "PUT /admin/v1/apps/notes": {
          body: result({ changes: [{ path: "events", action: "removed", effect: "webhook" }], webhook: { state: "kept", id: "h1", url: "https://notes.test/events", detail: "the manifest no longer names a webhook address; the endpoint stays" } }),
        },
      }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Update from manifest" }));
    paste('{"slug":"notes"}');
    press("Preview changes");
    expect((await screen.findByRole("region", { name: "Webhook endpoint" })).textContent).toContain("the endpoint stays");
  });

  it("applied twice reports no change, and there is nothing to apply", async () => {
    renderPortal("/operator/apps/notes", routes({ "PUT /admin/v1/apps/notes": { body: result({ changed: false }) } }));
    fireEvent.click(await screen.findByRole("button", { name: "Update from manifest" }));
    paste('{"slug":"notes"}');
    press("Preview changes");
    await screen.findByText(/No changes/);
    expect(screen.getByRole("button", { name: "Apply changes" })).toHaveProperty("disabled", true);
  });

  it("says what happens to the sign-in client, and shows its secret once", async () => {
    const sent: string[] = [];
    renderPortal(
      "/operator/apps/notes",
      routes({
        "PUT /admin/v1/apps/notes": () => {
          const dry = sent.push("put") < 2;
          // the manifest is stored already: only the client is missing
          return { body: result({ changed: false, dry_run: dry, client: { client_id: "notes", state: "created", changes: [], ...(dry ? {} : { secret: "kc-secret-1" }) } }) };
        },
      }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Update from manifest" }));
    paste('{"slug":"notes"}');
    press("Preview changes");
    expect((await screen.findByRole("region", { name: "Sign-in client" })).textContent).toContain("will be created in Keycloak");
    press("Apply changes");
    const secret = await screen.findByLabelText("Client secret");
    expect(secret).toHaveProperty("value", "kc-secret-1");
    press("I have copied it");
    await waitFor(() => expect(screen.queryByDisplayValue("kc-secret-1")).toBeNull());
  });

  it("leaves a client made by hand alone and says so", async () => {
    renderPortal(
      "/operator/apps/notes",
      routes({ "PUT /admin/v1/apps/notes": { body: result({ changed: false, client: { client_id: "notes", state: "unmanaged", detail: "the realm already has a client", changes: [] } }) } }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Update from manifest" }));
    paste('{"slug":"notes"}');
    press("Preview changes");
    expect((await screen.findByRole("region", { name: "Sign-in client" })).textContent).toContain("The realm already has a client");
    expect(screen.getByRole("button", { name: "Apply changes" })).toHaveProperty("disabled", true);
  });

  it("stays to say that the client could not be made", async () => {
    let n = 0;
    renderPortal(
      "/operator/apps/notes",
      routes({
        "PUT /admin/v1/apps/notes": () => ({
          body: result({ client: n++ === 0 ? { client_id: "notes", state: "created", changes: [] } : { client_id: "notes", state: "failed", detail: "Keycloak did not answer; apply the manifest again", changes: [] } }),
        }),
      }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Update from manifest" }));
    paste('{"slug":"notes"}');
    press("Preview changes");
    fireEvent.click(await screen.findByRole("button", { name: "Apply changes" }));
    await screen.findByText("Notes: the manifest is stored");
    screen.getByText(/Keycloak did not answer/);
  });

  it("registers a new app under the manifest's slug, and shows why one is refused", async () => {
    const { calls } = renderPortal(
      "/operator/apps",
      routes({
        "PUT /admin/v1/apps/bad": problem(422, "invalid", "an app needs at least one permission its code checks"),
        "PUT /admin/v1/apps/reports": () => ({ body: result({ app: reports, created: true, changes: [{ path: "slug", action: "added", after: "reports" }] }) }),
      }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Register app" }));
    paste("{}");
    press("Preview changes");
    expect((await screen.findByRole("alert")).textContent).toContain('"slug"');
    paste('{"slug":"bad"}');
    press("Preview changes");
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("at least one permission"));
    paste('{"slug":"reports"}');
    press("Preview changes");
    fireEvent.click(await screen.findByRole("button", { name: "Register" }));
    await screen.findByText("Reports registered");
    await screen.findByRole("heading", { level: 1, name: "Reports" });
    expect(calls).toContain("PUT /admin/v1/apps/reports?dry_run=true");
  });
});

describe("an app's secrets and webhooks", () => {
  it("shows a new secret once and revokes one after asking", async () => {
    const { calls } = renderPortal(
      "/operator/apps/notes",
      routes({
        "POST /admin/v1/apps/notes/secrets": { status: 201, body: { ...secretRow, id: "s2", secret: "mts_only_once" } },
        "DELETE /admin/v1/apps/notes/secrets/s1": { status: 204 },
      }),
    );
    const section = await screen.findByRole("region", { name: "Secrets" });
    await within(section).findByText("ci");
    press("New secret");
    fireEvent.change(screen.getByLabelText("Label"), { target: { value: "prod" } });
    press("Create secret");
    expect((await screen.findByLabelText("Secret")) as HTMLInputElement).toHaveProperty("value", "mts_only_once");
    press("I have copied it");
    await waitFor(() => expect(screen.queryByDisplayValue("mts_only_once")).toBeNull());
    fireEvent.click(within(section).getByRole("button", { name: "Revoke" }));
    expect(calls).not.toContain("DELETE /admin/v1/apps/notes/secrets/s1");
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Revoke" }));
    await screen.findByText("Secret revoked");
    expect(calls).toContain("DELETE /admin/v1/apps/notes/secrets/s1");
  });

  it("adds, tests and restarts a webhook, a restart only after confirming what it skips", async () => {
    const sent: unknown[] = [];
    renderPortal(
      "/operator/apps/notes",
      routes({
        "GET /admin/v1/apps/notes/webhooks": { body: { items: [hook] } },
        "POST /admin/v1/apps/notes/webhooks": { status: 201, body: { ...hook, id: "h2", status: "active", secret: "whsec_once" } },
        "POST /admin/v1/apps/notes/webhooks/h1/test": { body: { ok: false, status: 503, error: "receiver answered 503" } },
        "POST /admin/v1/apps/notes/webhooks/h1:restart": (body) => {
          sent.push(body);
          return { body: { webhook: hook, skipped: { retained_events: 7, history_pruned: false } } };
        },
        "PATCH /admin/v1/apps/notes/webhooks/h1": problem(409, "conflict", "restart it"),
      }),
    );
    const row = await screen.findByRole("group", { name: hook.url });
    expect(row.textContent).toContain("nothing has been delivered");
    fireEvent.click(within(row).getByRole("button", { name: "Test" }));
    expect((await within(row).findByRole("status")).textContent).toContain("503");
    fireEvent.click(within(row).getByRole("button", { name: "Restart" }));
    expect(sent).toEqual([]);
    press("Skip and restart");
    await screen.findByText("7 of the app's events were skipped.");
    expect(sent).toEqual([{ skip_missed_events: true }]);
    press("Add webhook");
    fireEvent.change(screen.getByLabelText("Address"), { target: { value: "https://notes.test/two" } });
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Add webhook" }));
    expect((await screen.findByLabelText("Signing key")) as HTMLInputElement).toHaveProperty("value", "whsec_once");
  });

  it("rotates a webhook's signing secret after asking, and shows the new one once", async () => {
    renderPortal(
      "/operator/apps/notes",
      routes({
        "GET /admin/v1/apps/notes/webhooks": { body: { items: [{ ...hook, status: "active" }] } },
        "POST /admin/v1/apps/notes/webhooks/h1:rotate-secret": { body: { ...hook, status: "active", secret: "whsec_rotated" } },
      }),
    );
    const row = await screen.findByRole("group", { name: hook.url });
    fireEvent.click(within(row).getByRole("button", { name: "Rotate secret" }));
    press("Rotate");
    expect(((await screen.findByLabelText("Signing secret")) as HTMLInputElement).value).toBe("whsec_rotated");
  });

  it("are not asked for by anyone else", async () => {
    const { calls } = renderPortal("/operator/apps/notes", signedIn("owner"));
    await screen.findByText("Page not found");
    expect(calls.some((c) => c.includes("/admin/v1/"))).toBe(false);
  });
});
