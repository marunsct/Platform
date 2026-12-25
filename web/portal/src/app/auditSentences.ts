// SPDX-License-Identifier: Apache-2.0
// An audit event as a sentence: who did what, with today's names. The templates are in auditActions.json, one or more
// for each action: the first whose placeholders the event fills is used. "action|self" is for people who did it to
// themselves, and "family.*" for actions made at run time. internal/api/auditactions_test.go asks for one for every
// action maturad records.
import type { AuditEvent, AuditNames } from "../lib/types";
import templates from "./auditActions.json";

const TEMPLATES = templates as Record<string, string | string[] | undefined>;
const FAMILIES = Object.keys(TEMPLATES).filter((k) => k.endsWith(".*"));
const LONGEST = 200;
const UUID = /^[0-9a-f]{8}-[0-9a-f-]{27}$/i;

const words = (s: string) => s.replace(/[._-]+/g, " ").trim();
const oneLine = (s: string) => s.replace(/[\p{Cc}\u202a-\u202e\u2066-\u2069]+/gu, " ").trim();
/** Text of an event or a name: short, on one line, and unable to reorder the text around it. */
const plain = (s: string) => oneLine(s).slice(0, LONGEST);
const text = (v: unknown) => (typeof v === "string" ? plain(v) : typeof v === "number" ? String(v) : "");
const counted = (n: unknown) => (typeof n === "number" ? (n === 1 ? "1 person" : `${n} people`) : "");
const short = (id: string) => (UUID.test(id) ? id.slice(0, 8) : plain(id));

/** One event and the names of its page, as the templates' placeholders see them. */
function reader(e: AuditEvent, names: AuditNames | undefined) {
  const data = (e.data && typeof e.data === "object" ? e.data : {}) as Record<string, unknown>;
  const segments = (e.target ?? "").split("/");
  /** What follows one of these words in the target: tenants/<id>/members/<id>. */
  const target = (...after: string[]) => {
    const i = segments.findIndex((s, n) => after.includes(s) && !!segments[n + 1]);
    return i < 0 ? "" : segments[i + 1]!;
  };
  const named = (kind: keyof AuditNames, id: string) => plain(names?.[kind]?.[id] ?? "");
  const who = (id: string) => named("users", id) || named("agents", id);
  const personId = text(data.user_id) || text(data.subject_id) || target("members", "users");
  const agentId = text(data.agent_id) || target("agents");

  function actor(): string {
    const { kind, id, email } = e.actor;
    const name = (id && who(id)) || plain(email ?? "") || (id ? short(id) : "");
    switch (kind) {
      case "system":
        return "Matura";
      case "directory":
        return "Directory sync";
      case "operator":
        return `${name || "Someone"} (operator)`;
      case "operator-token":
        return `An operator token${id ? ` (${short(id)})` : ""}`;
      case "agent":
      case "service": {
        const self = `${name || "Unknown"} (${kind === "agent" ? "agent" : "service account"})`;
        const f = e.actor.on_behalf_of;
        return f ? `${self} for ${who(f) || short(f)}` : self;
      }
      default:
        return name || "Someone";
    }
  }

  function person(): string {
    if (!personId || personId === "unknown") return "";
    // the record of a member or an account says who it was, also when the id has no name any more
    const own = /^(membership|user)\./.test(e.action) ? text(data.display_name) || text(data.email) : "";
    return who(personId) || own || (e.actor.id === personId ? plain(e.actor.email) : "") || short(personId);
  }

  const values: Record<string, () => string> = {
    actor,
    actor_email: () => plain(e.actor.email ?? ""),
    person,
    people: () => counted(data.people),
    agent: () => named("agents", agentId) || text(data.agent_name) || (e.action.startsWith("agent.") ? text(data.name) : "") || short(agentId),
    app: () => {
      const slug = text(data.app) || target("apps");
      return named("apps", slug) || slug;
    },
    role: () => text(data.role) || text(data.tenant_role),
    workspace: () => {
      const id = text(data.workspace_id) || target("workspaces");
      return id && (named("workspaces", id) || (e.action.startsWith("workspace.") ? text(data.name) : "") || short(id));
    },
    collection: () => {
      const id = text(data.collection_id) || target("role-collections");
      return id && (named("collections", id) || text(data.collection) || (e.action.startsWith("role_collection.") ? text(data.name) : "") || short(id));
    },
    // only the installation's log says which organisation; an organisation's own log is about itself
    organisation: () => {
      const id = e.tenant_id ? "" : target("tenants");
      return id && (named("tenants", id) || (/^operator\.tenant\.(created|renamed)$/.test(e.action) ? text(data.name) : "") || short(id));
    },
    service: () => text(data.service) || target("bindings", "services", "data"),
  };
  const value = (placeholder: string): string => {
    const [name = "", how] = placeholder.split(":");
    const v = values[name]?.() ?? text(data[name]);
    return how === "words" ? words(v) : v;
  };
  return { data, value, who, self: !!personId && personId === e.actor.id };
}

/** The template with its placeholders filled in, or nothing when the event lacks one of them. */
function fill(template: string, value: (placeholder: string) => string): string | undefined {
  let whole = true;
  const out = template.replace(/\{([\w:]+)\}/g, (_, p: string) => {
    const v = value(p);
    whole &&= !!v;
    return v;
  });
  return whole ? out : undefined;
}

const APP_EVENT = /^app\.event\.([a-z0-9-]+)\.(.+)$/;
const appName = (slug: string, names?: AuditNames) => plain(names?.apps?.[slug] ?? slug);

/** Who did what an app reports, by name, and the app whose word that is; nothing for Matura's own events. */
export function reported(e: AuditEvent, names?: AuditNames): { actor: string; app: string } | undefined {
  const slug = APP_EVENT.exec(e.action)?.[1];
  if (!slug) return undefined;
  const { kind, id, email } = e.actor;
  const app = appName(slug, names);
  if (kind === "app") return { actor: app, app };
  const name = id ? names?.users?.[id] || names?.agents?.[id] : "";
  return { actor: plain(name || email) || (id ? short(id) : kind), app };
}

/** An event an app wrote: app.event.<slug>.<name>, with what the app says of it. It starts with the app: it is its word. */
function appEvent(e: AuditEvent, names: AuditNames | undefined, r: ReturnType<typeof reader>): string | undefined {
  const [, slug, name] = APP_EVENT.exec(e.action) ?? [];
  if (!slug || !name) return undefined;
  const said = r.data.summary;
  const what = typeof said === "string" && [...said].length <= LONGEST ? oneLine(said).replace(/\.$/, "") : "";
  const who = e.actor.kind === "app" ? "" : `${r.value("actor")}: `;
  const notes = [r.data.outcome === "refused" && "refused", r.data.unconfirmed_for && "person not confirmed"].filter(Boolean).join(", ");
  return `${appName(slug, names)}: ${who}${what || words(name)}${notes && ` (${notes})`}.`;
}

export function sentence(e: AuditEvent, names?: AuditNames): string {
  const r = reader(e, names);
  const known =
    (r.self && TEMPLATES[`${e.action}|self`]) || TEMPLATES[e.action] || TEMPLATES[FAMILIES.find((f) => e.action.startsWith(f.slice(0, -1))) ?? ""] || [];
  let out: string | undefined;
  for (const t of [known].flat()) if ((out = fill(t, r.value))) break;
  out ??= appEvent(e, names, r) ?? `${r.value("actor")}: ${words(plain(e.action))}.`;
  return e.actor.via?.kind === "assistant" ? out.replace(/\.$/, " (through the assistant).") : out;
}

/** The names of several pages together. */
export function mergeNames(pages: { names?: AuditNames }[]): AuditNames {
  const out: AuditNames = {};
  for (const { names } of pages) for (const [kind, some] of Object.entries(names ?? {})) out[kind as keyof AuditNames] = { ...out[kind as keyof AuditNames], ...some };
  return out;
}

export interface ActionGroup {
  label: string;
  /** Starts of actions, as the address and the server take them: separated by commas, ten at most. */
  value: string;
}
const group = (label: string, ...prefixes: string[]): ActionGroup => ({ label, value: prefixes.join(",") });

/** What the filter of an organisation's log offers. */
export const TENANT_GROUPS: ActionGroup[] = [
  group("People", "membership.", "invitation.", "user.", "signup", "member."),
  group("Access", "grant.", "api_key.", "role_collection.", "app.role.", "tenant.access.", "access_review.", "authz."),
  group("Apps", "tenant_app.", "app.", "binding.", "placement."),
  group("Sign-in and security", "sso.", "scim", "domain.", "security_policy.", "session.", "user.sign", "account.", "member.", "revocation.", "tenant_key."),
  group("Agents", "agent.", "assistant.", "outside_client."),
  group("Organisation", "tenant.", "workspace.", "audit", "tenant_key.", "tenant_export.", "support_access.", "usage.", "billing."),
];

/** What the filter of the installation's log offers. */
export const INSTALLATION_GROUPS: ActionGroup[] = [
  group("Operators", "operator", "installation."), // installation.seeded makes an operator
  group("People", "user.", "account.", "session.", "signin.", "revocation."),
  group("Apps", "app.", "binding.", "placement."),
  group("Installation", "db_server.", "service_instance.", "plan.", "keys.", "assistant.", "audit", "billing.", "evidence.", "reconcile.", "fga."),
  group("Refused requests", "authz."),
];
