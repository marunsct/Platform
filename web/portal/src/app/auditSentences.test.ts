// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from "vitest";
import type { AuditEvent, AuditNames } from "../lib/types";
import actions from "./auditActions.json";
import { INSTALLATION_GROUPS, mergeNames, sentence, TENANT_GROUPS } from "./auditSentences";

const ANA = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d01";
const BEN = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d02";
const BOT = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d03";
const ORG = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d04";
const names: AuditNames = { users: { [ANA]: "Ana Ito", [BEN]: "Ben Okoro" }, agents: { [BOT]: "Report bot" }, apps: { notes: "Notes" }, workspaces: { w1: "Legal" }, collections: { c1: "Editors" } };
const ana = { kind: "user", id: ANA, email: "ana@acme.example" };

const event = (action: string, more: Partial<AuditEvent> = {}): AuditEvent => ({
  id: 1, tenant_id: ORG, seq: 1, time: "2026-01-01T00:00:00Z", actor: ana, action, target: `tenants/${ORG}`, request_id: "", ip: "", user_agent: "", data: {}, prev_hash: "", hash: "", ...more,
});
const say = (action: string, more?: Partial<AuditEvent>, n: AuditNames | undefined = names) => sentence(event(action, more), n);

describe("a sentence for an audit event", () => {
  it.each<[string, string, Partial<AuditEvent>]>([
    ["Ana Ito added Ben Okoro as member.", "membership.added", { data: { user_id: BEN, tenant_role: "member" } }],
    ["Ana Ito joined as owner.", "membership.added", { data: { user_id: ANA, tenant_role: "owner" } }],
    ["Ana Ito gave Ben Okoro the role editor in Notes.", "grant.added", { data: { subject_id: BEN, app: "notes", role: "editor", workspace_id: null } }],
    ["Ana Ito gave Ben Okoro the role editor in Notes, workspace Legal.", "grant.added", { data: { subject_id: BEN, app: "notes", role: "editor", workspace_id: "w1" } }],
    ["olga@host.example (operator) suspended this organisation.", "tenant.suspended", { actor: { kind: "operator", id: "x", email: "olga@host.example" } }],
    ["Ben Okoro signed in.", "user.signed_in", { actor: { kind: "user", id: BEN, email: "ben@acme.example" } }],
    ["A sign-in for ben@acme.example failed.", "user.sign_in_failed", { actor: { kind: "user", id: null, email: "ben@acme.example" }, target: "users/unknown" }],
    ["A sign-in failed.", "user.sign_in_failed", { actor: { kind: "user", id: null, email: "" }, target: "users/unknown" }],
    ["Ana Ito enabled Notes.", "tenant_app.enabled", { data: { app: "notes" } }],
    ["Directory sync removed Mia Chen.", "membership.removed", { actor: { kind: "directory", id: null, email: "scim" }, data: { user_id: "gone", display_name: "Mia Chen" } }],
    ["Report bot (agent) for Ana Ito created the workspace Legal.", "workspace.created", { actor: { kind: "agent", id: BOT, email: "", on_behalf_of: ANA }, target: `tenants/${ORG}/workspaces/w1` }],
    ["Ana Ito gave 3 people the role collection Editors.", "role_collection.assigned", { target: `tenants/${ORG}/role-collections/c1`, data: { people: 3, group: "" } }],
    ["Ana Ito invited dan@acme.example as member (through the assistant).", "invitation.created", { actor: { ...ana, via: { kind: "assistant" } }, data: { email: "dan@acme.example", tenant_role: "member" } }],
    ["Ana Ito was refused a request (ip not allowed).", "authz.denied", { data: { reason: "ip-not-allowed" } }],
    ["olu@host.example was made an operator from the command line.", "operator.added", { tenant_id: null, actor: { kind: "system", id: null, email: "" }, target: `users/${BEN}`, data: { email: "olu@host.example", by: "maturad operator" } }],
    ["olu@host.example was removed as an operator from the command line.", "operator.removed", { tenant_id: null, actor: { kind: "system", id: null, email: "" }, target: `users/${BEN}`, data: { email: "olu@host.example", by: "maturad operator" } }],
    ["Matura set up the quick start: sample people, an organisation and an app.", "installation.seeded", { tenant_id: null, actor: { kind: "system", id: null, email: "" }, target: "installation", data: { apps: ["notes"], operators: ["olga@quickstart.test"], organisation: "acme", people: ["olga@quickstart.test"] } }],
    ["Ana Ito recorded evidence: restore test.", "evidence.restore-test", { data: { kind: "restore-test" } }],
  ])("%s", (want, action, more) => {
    expect(say(action, more)).toBe(want);
  });

  it("falls back to short ids, never to an empty place, when there are no names", () => {
    const n = {};
    expect(say("grant.added", { actor: { kind: "user", id: ANA, email: "" }, data: { subject_id: BEN, app: "notes", role: "editor" } }, n)).toBe("0192b7a4 gave 0192b7a4 the role editor in notes.");
  });

  it("puts an action it does not know in words, and never shows its data", () => {
    expect(say("tenant.shiny_thing.updated", { data: { secret: { a: 1 } } })).toBe("Ana Ito: tenant shiny thing updated.");
    // a known action whose event lacks what its sentence needs
    expect(say("domain.added")).toBe("Ana Ito: domain added.");
  });

  it("says which organisation in the installation's log only", () => {
    const target = `tenants/${ORG}`;
    const operator = { kind: "operator", id: ANA, email: "" };
    expect(say("operator.tenant.status.changed", { tenant_id: null, actor: operator, target, data: { status: "suspended" } }, { ...names, tenants: { [ORG]: "Acme" } })).toBe(
      "Ana Ito (operator) changed the status of Acme to suspended.",
    );
    expect(say("binding.data_held", { target: `${target}/apps/notes/bindings/main` }, { ...names, tenants: { [ORG]: "Acme" } })).toContain("this organisation's data in Notes");
  });

  it("shows an app's own event with what the app says of it, always as the app's word", () => {
    const app = { kind: "app", id: "x", email: "" };
    const bot = { kind: "agent", id: BOT, email: "" };
    const summary = "Exported workflow 12 as PDF.";
    for (const [want, actor, data] of [
      ["Notes: Exported workflow 12 as PDF.", app, { summary }],
      ["Notes: Report bot (agent) for Ana Ito: Exported workflow 12 as PDF.", { ...bot, on_behalf_of: ANA }, { summary, for: ANA, agent: BOT }],
      ["Notes: Report bot (agent): workflow exported.", bot, { agent: BOT }],
      ["Notes: Ana Ito: Exported workflow 12 as PDF (refused).", ana, { summary, for: ANA, outcome: "refused" }],
      ["Notes: workflow exported (refused).", app, { outcome: "refused" }],
      ["Notes: workflow exported.", app, { summary: "x".repeat(201) }],
      ["Notes: workflow exported.", app, { summary: { a: 1 }, outcome: "ok" }],
      [`Notes: ${"\u{1f600}".repeat(200)}.`, app, { summary: "\u{1f600}".repeat(200) }],
    ] as const) {
      expect(say("app.event.notes.workflow.exported", { actor, data })).toBe(want);
    }
    expect(say("app.event.other.page_published", { actor: app })).toBe("other: page published.");
    expect(say("app.event.notes.page_published", { actor: app, data: { unconfirmed_for: BEN, outcome: "refused" } })).toBe("Notes: page published (refused, person not confirmed).");
  });

  it("does not take an app's event for one of Matura's own, whatever the app is called", () => {
    const called = { ...names, apps: { role: "role" } };
    const data = { app: "notes", name: "admin", summary: "made the role admin of Notes" };
    expect(say("app.role.created", { data })).toBe("Ana Ito made the role admin of Notes.");
    expect(say("app.event.role.created", { data }, called)).toBe("role: Ana Ito: made the role admin of Notes.");
    // and nothing else is taken for an app's
    expect(say("app.notes.shiny", { actor: { kind: "app", id: "x", email: "notes" }, data })).toBe("notes: app notes shiny.");
  });

  it("takes line breaks and marks that turn text around out of names and data", () => {
    expect(say("tenant_app.enabled", { data: { app: "notes" } }, { ...names, apps: { notes: "No\u202etes\n!" } })).toBe("Ana Ito enabled No tes !.");
  });

  it("merges the names of several pages", () => {
    expect(mergeNames([{ names: { users: { a: "A" } } }, {}, { names: { users: { b: "B" }, apps: { n: "N" } } }])).toEqual({ users: { a: "A", b: "B" }, apps: { n: "N" } });
  });
});

describe("the templates", () => {
  const all = Object.entries(actions).flatMap(([a, t]) => [t].flat().map((s) => [a, s] as const));
  it("are sentences without codes", () => {
    for (const [action, t] of all) {
      expect(t, action).toMatch(/^[A-Z{].*\.$/);
      expect(t.replace(/\{[\w:]+\}/g, ""), action).not.toMatch(/[_{}]|\w\.\w/);
    }
  });
  it("are each within a choice of a filter, and each choice asks for ten starts at most", () => {
    const starts = [...TENANT_GROUPS, ...INSTALLATION_GROUPS].flatMap((g) => g.value.split(","));
    for (const [action] of all) expect(starts.some((s) => action.startsWith(s)), action).toBe(true);
    for (const g of [...TENANT_GROUPS, ...INSTALLATION_GROUPS]) expect(g.value.split(",").length, g.label).toBeLessThanOrEqual(10);
  });
});
