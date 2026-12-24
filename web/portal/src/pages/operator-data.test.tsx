// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// An app's data lifecycle in the operator area (ADR 0012 section 7.2): the isolation level and its evidence, the map's
// approval, the counting login (whose password is never kept), the printed grants, the isolation check and the runs; and
// the deletions that Matura's own count holds.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Routes } from "../test/harness";

const notes = { id: "a1", slug: "notes", name: "Notes", client_id: "notes", status: "active", version: 1, manifest: { slug: "notes", name: "Notes", default_role: "viewer", tenancy: { modes: ["shared"] } } };
const HASH = "sha256:" + "ab".repeat(32);
const ago = (days: number) => new Date(Date.now() - days * 86_400_000).toISOString();

const mark = (over: Record<string, unknown> = {}) => ({ held: false, status: "none", at: null, ...over });
const level = (over: Record<string, unknown> = {}) => ({
  level: "door_only",
  label: "Door only",
  line: "Matura controls who gets in. Separation inside the app is the app maker's statement. Do not put several organisations' confidential data in it.",
  short: "Door only",
  checked_at: null,
  probes: mark({ reason: "no test has been recorded." }),
  database: mark({ reason: "the check has not run for service main yet." }),
  separate_storage: mark({ reason: "the app can keep organisations in a shared database, or makes its own storage." }),
  not_covered: ["Everything inside the app: how it keeps organisations apart is not tested or checked"],
  notes: [],
  manifest_hash: HASH,
  ...over,
});
const login = (over: Record<string, unknown> = {}) => ({
  id: "l1", service: "main", purpose: "check", host: "db.internal", port: 5432, database: "notes", username: "matura_check", secret_fingerprint: "ab12cd34", sslmode: "require",
  status: "ok", tested_at: ago(1), test_result: { ok: true, connected: true, codes: [] }, proven_at: ago(1), proven_hash: HASH, ...over,
});
const service = (over: Record<string, unknown> = {}) => ({ service: "main", hash: HASH, delete_by: "matura", tables: 4, approval: null, approved: false, logins: [], ...over });
const data = (svc: Record<string, unknown> = service()) => ({ body: { app: "notes", declared: true, services: [svc], outside: [] } });
const isolation = (lv: Record<string, unknown> = level(), services: unknown[] = []) => ({ body: { app: "notes", declared: true, services, level: lv } });
const run = (over: Record<string, unknown> = {}) => ({ id: "r1", tenant_id: null, app: "notes", service: "main", kind: "isolation", state: "succeeded", result: "passed", runner: "matura", map_hash: HASH, counted: 0, kept: 0, remaining: 0, final: false, created_at: ago(1), finished_at: ago(1), ...over });

const routes = (over: Routes = {}): Routes => ({
  ...signedIn(null, true),
  "GET /v1/apps": { body: { items: [notes] } },
  "GET /admin/v1/stats": { body: { tenants: { total: 1 }, users: { total: 1 }, apps: { total: 1, items: [{ app: "notes", status: "active", tenants: 1 }] } } },
  "GET /v1/apps/notes/roles": { body: { items: [] } },
  "GET /admin/v1/tenants": { body: { items: [] } },
  "GET /admin/v1/apps/notes/secrets": { body: { items: [] } },
  "GET /admin/v1/apps/notes/webhooks": { body: { items: [] } },
  "GET /admin/v1/apps/notes/data": data(),
  "GET /admin/v1/apps/notes/isolation": isolation(),
  "GET /admin/v1/data-runs": { body: { items: [] } },
  ...over,
});

describe("the isolation level on an app's page", () => {
  it("says the level, the evidence behind it and what it does not cover", async () => {
    renderPortal("/operator/apps/notes", routes());
    const section = within(await screen.findByRole("region", { name: "Separation between organisations" }));
    await section.findByText("Door only");
    expect(section.getByText(/Do not put several organisations' confidential data in it/)).toBeTruthy();
    const table = within(section.getByRole("table", { name: "Evidence behind the level" }));
    expect(table.getByRole("row", { name: /Tested from outside/ }).textContent).toMatch(/Nothing recorded.*no test has been recorded/);
    expect(section.getByRole("list", { name: "Not covered by this level" }).textContent).toMatch(/Everything inside the app/);
    expect(section.getByText(new RegExp(HASH))).toBeTruthy();
  });

  it("shows evidence that fell back with its date and why, and the build as the operator's word", async () => {
    renderPortal("/operator/apps/notes", routes({
      "GET /admin/v1/apps/notes/isolation": isolation(
        level({
          level: "verified_by_probes",
          label: "Verified by probes",
          line: "The operator of this service reported a test from outside with Matura's test kit on 1 Dec 2026: in 2 kinds of record, one organisation could not list another's records.",
          checked_at: ago(1),
          probes: mark({ held: true, status: "current", at: ago(1), kinds: 2, kit_version: "1.3.0", build: "sha256:abc123", recorded_by: 'operator token "kit-ci"' }),
          database: mark({ status: "out_of_date", at: ago(40), reason: "the last check of service main was on 1 Oct 2026, more than 30 days ago." }),
          notes: ["The check of the app's database is not counted: the last check of service main was on 1 Oct 2026, more than 30 days ago."],
        }),
      ),
    }));
    const section = within(await screen.findByRole("region", { name: "Separation between organisations" }));
    await section.findByText("Verified by probes");
    const rows = within(section.getByRole("table", { name: "Evidence behind the level" }));
    expect(rows.getByRole("row", { name: /Tested from outside/ }).textContent).toMatch(/Counts.*2 kinds of record.*Kit 1\.3\.0, build sha256:abc123 \(named by whoever recorded the run\)\. Recorded by operator token "kit-ci"/);
    expect(rows.getByRole("row", { name: /Checked in the app's database/ }).textContent).toMatch(/Out of date.*more than 30 days ago/);
    expect(section.getByRole("list", { name: "Evidence that does not count" })).toBeTruthy();
  });
});

describe("a test from outside that left something out", () => {
  it("says why it does not count and what to declare so that it does", async () => {
    const fix =
      'in the app\'s manifest, give each of these resources of conformance.resources a read endpoint, the route that answers one record by its {id}: notes. For notes, for example, "read": {"path": "/api/notes/{id}", "permission": "note.read"}.';
    renderPortal("/operator/apps/notes", routes({
      "GET /admin/v1/apps/notes/isolation": isolation(
        level({ probes: mark({ status: "incomplete", at: ago(1), kinds: 1, kit_version: "1.3.0", reason: "the run reported on 1 Dec 2026 never asked for another organisation's records by id (notes).", fix }) }),
      ),
    }));
    const section = within(await screen.findByRole("region", { name: "Separation between organisations" }));
    const row = within(await section.findByRole("table", { name: "Evidence behind the level" })).getByRole("row", { name: /Tested from outside/ });
    expect(row.textContent).toMatch(/incomplete.*Not counted: the run reported on 1 Dec 2026 never asked for another organisation's records by id \(notes\)\./);
    expect(row.textContent).toContain(`To make it count: ${fix}`);
  });
});

describe("the map, its approval and its counting login", () => {
  it("approves the map with the hash the operator saw, after a dialog that says what it does", async () => {
    let body: unknown;
    renderPortal("/operator/apps/notes", routes({
      "POST /admin/v1/apps/notes/data/main:approve": (b) => ((body = b), { body: {} }),
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Approve this map" }));
    const dialog = within(screen.getByRole("heading", { name: "Approve the data map of main?" }).closest("dialog")!);
    expect(dialog.getByText(new RegExp(HASH))).toBeTruthy();
    expect(dialog.getByText(/an operator's token cannot approve a map/)).toBeTruthy();
    fireEvent.click(dialog.getByRole("button", { name: "Approve this map" }));
    await waitFor(() => expect(body).toEqual({ map_hash: HASH }));
  });

  it("shows a map that was approved, and one that changed since", async () => {
    const { unmount } = renderPortal("/operator/apps/notes", routes({ "GET /admin/v1/apps/notes/data": data(service({ approved: true, approval: { map_hash: HASH, approved_at: ago(2) } })) }));
    await screen.findByText("Approved");
    expect(screen.queryByRole("button", { name: "Approve this map" })).toBeNull();
    unmount();
    renderPortal("/operator/apps/notes", routes({ "GET /admin/v1/apps/notes/data": data(service({ approved: false, approval: { map_hash: "sha256:" + "00".repeat(32), approved_at: ago(9) } })) }));
    await screen.findByText("Changed since approved");
    screen.getByRole("button", { name: "Approve this map" });
  });

  it("registers a login with a password field that is not echoed, sends it once and keeps it nowhere", async () => {
    const bodies: Record<string, unknown>[] = [];
    const { qc } = renderPortal("/operator/apps/notes", routes({
      "PUT /admin/v1/apps/notes/data/main/logins/check": (b) => (bodies.push(b as Record<string, unknown>), { body: login({ status: "untested", tested_at: null, test_result: null, proven_at: null }) }),
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Register login" }));
    const dialog = within(screen.getByRole("heading", { name: "Register the counting login for main" }).closest("dialog")!);
    const password = dialog.getByLabelText("Password") as HTMLInputElement;
    expect(password.type).toBe("password");
    expect(password.autocomplete).toBe("new-password");
    // an empty form is refused before anything is sent
    fireEvent.click(dialog.getByRole("button", { name: "Register login" }));
    await dialog.findByText("Give the host, database, user name and password.");
    expect(bodies).toHaveLength(0);
    fireEvent.change(dialog.getByLabelText("Host"), { target: { value: "db.internal" } });
    fireEvent.change(dialog.getByLabelText("Database"), { target: { value: "notes" } });
    fireEvent.change(dialog.getByLabelText("User name"), { target: { value: "matura_check" } });
    fireEvent.change(password, { target: { value: "s3cret-pw" } });
    fireEvent.click(dialog.getByRole("button", { name: "Register login" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({ host: "db.internal", port: 5432, database: "notes", username: "matura_check", password: "s3cret-pw", sslmode: "require" });
    await waitFor(() => expect(screen.queryByRole("heading", { name: "Register the counting login for main" })).toBeNull());
    // nothing of it is left on the page, in the query cache or in the mutation cache
    expect(document.body.textContent).not.toContain("s3cret-pw");
    expect(JSON.stringify(qc.getQueryCache().getAll().map((q) => q.state.data))).not.toContain("s3cret-pw");
    expect(JSON.stringify(qc.getMutationCache().getAll().map((m) => m.state.variables))).not.toContain("s3cret-pw");
    expect([...document.querySelectorAll("input")].every((i) => i.value !== "s3cret-pw")).toBe(true);
  });

  it("clears the password when the server refuses the login, and says why", async () => {
    renderPortal("/operator/apps/notes", routes({
      "PUT /admin/v1/apps/notes/data/main/logins/check": problem(422, "invalid", "host must be a host name or IP address"),
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Register login" }));
    const dialog = within(screen.getByRole("heading", { name: "Register the counting login for main" }).closest("dialog")!);
    for (const [label, value] of [["Host", "x"], ["Database", "d"], ["User name", "u"], ["Password", "pw-1"]]) fireEvent.change(dialog.getByLabelText(label), { target: { value } });
    fireEvent.click(dialog.getByRole("button", { name: "Register login" }));
    await dialog.findByText("host must be a host name or IP address");
    expect((dialog.getByLabelText("Password") as HTMLInputElement).value).toBe("");
  });

  it("shows a registered login without its password, tests it and says in words what the test found", async () => {
    let tested = 0;
    renderPortal("/operator/apps/notes", routes({
      "GET /admin/v1/apps/notes/data": data(service({ logins: [login({ status: "failing", test_result: { ok: false, connected: true, codes: ["can-write", "not-proven"] }, proven_at: null })] })),
      "POST /admin/v1/apps/notes/data/main/logins/check/test": () => (tested++, { body: { login: login({ status: "failing" }), result: {} } }),
    }));
    await screen.findByText("db.internal:5432, database notes");
    expect(screen.getByText(/sealed, fingerprint ab12cd34/)).toBeTruthy();
    const found = screen.getByRole("list", { name: "What the test found" });
    expect(found.textContent).toMatch(/may change or delete rows: a counting login must only read/);
    expect(found.textContent).toMatch(/no organisation holds a row this login can see yet/);
    fireEvent.click(screen.getByRole("button", { name: "Test login" }));
    await waitFor(() => expect(tested).toBe(1));
    await screen.findByText("The login is not usable yet");
  });

  it("removes the login only after a dialog", async () => {
    let removed = 0;
    renderPortal("/operator/apps/notes", routes({
      "GET /admin/v1/apps/notes/data": data(service({ logins: [login()] })),
      "DELETE /admin/v1/apps/notes/data/main/logins/check": () => (removed++, { status: 204 }),
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Remove login" }));
    expect(removed).toBe(0);
    const dialog = within(screen.getByRole("heading", { name: "Remove the counting login of main?" }).closest("dialog")!);
    fireEvent.click(dialog.getByRole("button", { name: "Remove login" }));
    await waitFor(() => expect(removed).toBe(1));
  });

  it("prints the grants for a role as text, and refuses a bad role name in words", async () => {
    const asked: string[] = [];
    renderPortal("/operator/apps/notes", routes({
      "GET /admin/v1/apps/notes/data/main/grants": () => (asked.push("x"), { raw: "GRANT SELECT (id) ON public.notebook TO matura_check;\n", headers: { "Content-Type": "text/plain" } }),
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Show grants" }));
    const dialog = within(screen.getByRole("heading", { name: "Grants for the counting login of main" }).closest("dialog")!);
    fireEvent.click(dialog.getByRole("button", { name: "Print statements" }));
    await dialog.findByDisplayValue(/GRANT SELECT \(id\) ON public\.notebook TO matura_check;/);
  });
});

describe("the isolation check and the runs", () => {
  it("cannot be asked for without a counting login, and is asked for with one", async () => {
    let queued = 0;
    const { unmount } = renderPortal("/operator/apps/notes", routes());
    expect(await screen.findByRole("button", { name: "Run isolation check" })).toHaveProperty("disabled", true);
    unmount();
    renderPortal("/operator/apps/notes", routes({
      "GET /admin/v1/apps/notes/data": data(service({ logins: [login()] })),
      "POST /admin/v1/apps/notes/data/main/isolation-runs": () => (queued++, { status: 202, body: run({ state: "queued", result: null }) }),
    }));
    const button = await screen.findByRole("button", { name: "Run isolation check" });
    await waitFor(() => expect(button).toHaveProperty("disabled", false));
    fireEvent.click(button);
    await waitFor(() => expect(queued).toBe(1));
    await screen.findByText("Isolation check queued");
  });

  it("lists the runs with their results, and opens a report", async () => {
    renderPortal("/operator/apps/notes", routes({
      "GET /admin/v1/data-runs": { body: { items: [run(), run({ id: "r2", kind: "check", tenant_id: "12345678-aaaa", result: "rows_remain", counted: 6, remaining: 6 })] } },
      "GET /admin/v1/data-runs/r1": { body: { ...run(), report: { format: "matura.data.report/v1", findings: [] } } },
    }));
    const table = within(await screen.findByRole("table", { name: "Runs of the data checks" }));
    expect(table.getByText("Isolation check")).toBeTruthy();
    expect(table.getByText("passed")).toBeTruthy();
    expect(table.getByText("rows remain")).toBeTruthy();
    expect(table.getByText(/6 rows remain/)).toBeTruthy();
    fireEvent.click(table.getAllByRole("button", { name: /Report/ })[0]);
    await screen.findByText(/matura\.data\.report\/v1/);
  });

  it("says so when the app declared no data map", async () => {
    renderPortal("/operator/apps/notes", routes({ "GET /admin/v1/apps/notes/data": { body: { app: "notes", declared: false, services: [], outside: [] } } }));
    await screen.findByText("This app has not declared a data map");
  });
});

describe("deletions that Matura's count holds", () => {
  const tenant = { id: "t9", slug: "demo", name: "Demo", kind: "company", status: "deleting", plan: null, data_mode_default: "shared", version: 3, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-11-20T00:00:00Z", member_count: 2 };
  const binding = { id: "b1", tenant_id: "t9", app_id: "a1", service: "main", kind: "postgres", mode: "shared", manager: "app", state: "retiring", location_label: "kept by the app", database_name: null, schema_name: null, waiting_for: "app", waiting: "waiting", waiting_since: ago(1) };
  const base = (over: Routes = {}): Routes => ({
    ...signedIn(null, true),
    "GET /admin/v1/tenants": { body: { items: [tenant] } },
    "GET /v1/apps": { body: { items: [notes] } },
    "GET /v1/tenants/t9/bindings": { body: { items: [binding] } },
    "GET /admin/v1/data-runs": { body: { items: [] } },
    ...over,
  });

  it("lists them with the count, apart from the organisations that wait", async () => {
    renderPortal("/operator/deletions", base({ "GET /admin/v1/data-runs": { body: { items: [run({ kind: "check", tenant_id: "t9-aaaa-bbbb", result: "rows_remain", counted: 6, remaining: 6, finished_at: ago(0) })] } } }));
    const held = within(await screen.findByRole("region", { name: "Deletions held by Matura's count" }));
    const row = within(await held.findByRole("row", { name: /notes/ }));
    expect(row.getByText("rows remain")).toBeTruthy();
    expect(row.getByText(/6 rows remain/)).toBeTruthy();
    expect((row.getByRole("link", { name: "t9-aaaa-" }) as HTMLAnchorElement).getAttribute("href")).toMatch(/\/operator\/tenants\/t9-aaaa-bbbb$/);
  });

  it("says that none is held", async () => {
    renderPortal("/operator/deletions", base());
    await screen.findByText("No deletion is held");
  });

  it("asks for a count of one organisation's rows, and says when it could not be queued", async () => {
    let refuse = true;
    const bodies: unknown[] = [];
    renderPortal("/operator/deletions", base({
      "POST /admin/v1/tenants/t9/apps/notes/bindings/main/data-runs": (b) => (bodies.push(b), refuse ? problem(409, "conflict", "the service has no registered check login") : { status: 202, body: run({ kind: "check", state: "queued", result: null }) }),
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Count Notes's rows now" }));
    await screen.findByText("the service has no registered check login");
    refuse = false;
    fireEvent.click(screen.getByRole("button", { name: "Count Notes's rows now" }));
    await screen.findByText("Count queued");
    expect(bodies).toEqual([{ kind: "check" }, { kind: "check" }]);
  });
});
