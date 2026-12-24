// SPDX-License-Identifier: Apache-2.0
// maturad's placement API over a real PostgreSQL, for the routing tests: storage and roles are created the way the
// provisioner creates them (internal/placement/provisioner.go), with password authentication.

import { randomUUID } from "node:crypto";

import pg from "pg";

import { MaturaAPI } from "../src/index.js";

export const adminUrl = process.env["MATURA_TEST_DATABASE_URL"];

export type Mode = "shared" | "schema" | "database";

export interface FakeTenant {
  id: string;
  mode: Mode;
  state: string;
  manager: string;
  suspended: boolean;
  database: string;
  user: string;
  owner: string;
  schema?: string;
  /** The connection limit its credentials say. */
  limit?: number;
}

export class FakeMatura {
  readonly app = "ts" + randomUUID().replaceAll("-", "").slice(0, 10);
  readonly tenants = new Map<string, FakeTenant>();
  readonly calls: string[] = [];
  down = false;
  before: ((what: string, tenant: string) => void | Promise<void>) | undefined;
  /** Answer every placement call with this tenant's placement. */
  otherAs: string | undefined;
  private readonly databases: string[] = [];
  readonly passwords = new Map<string, string>();
  readonly admin = new URL(adminUrl!);

  readonly api = new MaturaAPI({
    baseUrl: "http://matura", clientId: this.app, clientSecret: "s",
    fetch: (input, init) => this.handle(new URL(String(input)), init ?? {}),
  });

  async run(database: string | null, statements: string[], user?: string): Promise<void> {
    const url = new URL(this.admin);
    if (database) url.pathname = "/" + database;
    if (user) {
      url.username = user;
      url.password = encodeURIComponent(this.passwords.get(user)!);
    }
    url.search = "";
    const client = new pg.Client({ connectionString: url.toString() });
    await client.connect();
    try {
      for (const s of statements) await client.query(s);
    } finally {
      await client.end();
    }
  }

  private async role(name: string): Promise<void> {
    if (this.passwords.has(name)) return;
    const password = randomUUID() + "@:/?#'"; // characters a URL or a quote would trip over
    this.passwords.set(name, password);
    await this.run(null, [`CREATE ROLE ${name} LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS NOINHERIT `
      + `PASSWORD '${password.replaceAll("'", "''")}'`]);
  }

  async database(name: string, owner?: string): Promise<boolean> {
    if (this.databases.includes(name)) return false;
    await this.run(null, owner ? [`GRANT ${owner} TO CURRENT_USER`, `CREATE DATABASE ${name} OWNER ${owner}`]
      : [`CREATE DATABASE ${name}`]);
    this.databases.push(name);
    await this.run(null, [`REVOKE ALL ON DATABASE ${name} FROM PUBLIC`]);
    return true;
  }

  /** A ready tenant whose storage has a table `note` with one row "of <tenant>". */
  async tenant(mode: Mode): Promise<FakeTenant> {
    const id = randomUUID();
    const short = id.slice(-12);
    let t: FakeTenant;
    let fresh = true;
    const base = { id, mode, state: "ready", manager: "platform", suspended: false };
    if (mode === "shared") {
      t = { ...base, database: `${this.app}_shared`, owner: `${this.app}_owner`, user: `${this.app}_app` };
      await this.role(t.owner);
      await this.role(t.user);
      fresh = await this.database(t.database, t.owner);
      if (fresh) {
        await this.run(null, [`GRANT CONNECT ON DATABASE ${t.database} TO ${t.user}`]);
        const defaults = `ALTER DEFAULT PRIVILEGES FOR ROLE ${t.owner} IN SCHEMA public GRANT`;
        await this.run(t.database, [`GRANT USAGE ON SCHEMA public TO ${t.user}`,
          `${defaults} SELECT, INSERT, UPDATE, DELETE ON TABLES TO ${t.user}`,
          `${defaults} USAGE, SELECT ON SEQUENCES TO ${t.user}`, `ALTER SCHEMA public OWNER TO ${t.owner}`]);
      }
    } else if (mode === "schema") {
      const role = `${this.app}_t_${short}`;
      t = { ...base, database: `${this.app}_bridge`, user: role, owner: role, schema: `t_${short}` };
      await this.role(role);
      await this.database(t.database);
      await this.run(null, [`GRANT CONNECT ON DATABASE ${t.database} TO ${role}`, `GRANT ${role} TO CURRENT_USER`]);
      await this.run(t.database, ["REVOKE ALL ON SCHEMA public FROM PUBLIC",
        `CREATE SCHEMA IF NOT EXISTS ${t.schema} AUTHORIZATION ${role}`,
        `ALTER ROLE ${role} IN DATABASE ${t.database} SET search_path = ${t.schema}`]);
    } else {
      const name = `${this.app}_t_${short}`;
      t = { ...base, database: name, user: name, owner: name };
      await this.role(name);
      await this.database(name, name);
    }
    const table = [
      "CREATE TABLE note (id serial PRIMARY KEY, tenant_id uuid NOT NULL, body text NOT NULL)",
      "ALTER TABLE note ENABLE ROW LEVEL SECURITY", "ALTER TABLE note FORCE ROW LEVEL SECURITY",
      "CREATE POLICY tenant_isolation ON note USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid)",
    ];
    await this.run(t.database, [...(fresh ? table : []), "BEGIN",
      `SELECT set_config('matura.tenant_id', '${id}', true)`,
      `INSERT INTO note (tenant_id, body) VALUES ('${id}', 'of ${id}')`, "COMMIT"], t.owner);
    this.tenants.set(id, t);
    return t;
  }

  async rotate(t: FakeTenant): Promise<void> {
    const password = randomUUID();
    this.passwords.set(t.user, password);
    await this.run(null, [`ALTER ROLE ${t.user} PASSWORD '${password}'`]);
  }

  async drop(): Promise<void> {
    await this.run(null, this.databases.map((db) => `DROP DATABASE IF EXISTS ${db} WITH (FORCE)`));
    await this.run(null, [...this.passwords.keys()].map((r) => `DROP ROLE IF EXISTS ${r}`));
  }

  asked(what: string, tenant: string): number {
    return this.calls.filter((c) => c === `${what} ${tenant}`).length;
  }

  reset(): void {
    for (const t of this.tenants.values()) Object.assign(t, { state: "ready", manager: "platform", suspended: false, limit: undefined });
    this.calls.length = 0;
    this.down = false;
    this.before = undefined;
    this.otherAs = undefined;
  }

  async handle(url: URL, init: RequestInit): Promise<Response> {
    if (this.down) throw new TypeError("fetch failed");
    const parts = url.pathname.split("/"); // "", v1, apps, <app>, placements, <tenant>[, credentials]
    const id = parts[5]!;
    const what = parts.length > 6 ? "credentials" : "placement";
    this.calls.push(`${what} ${id}`);
    await this.before?.(what, id);
    const answer = (status: number, body: unknown): Response => new Response(JSON.stringify(body), { status });
    const problem = (status: number, type: string): Response =>
      answer(status, { type: "urn:matura:problem:" + type, status, detail: type });
    const t = this.tenants.get(id);
    if (!t) return problem(404, "not-found");
    if (what === "placement") {
      const p = this.otherAs ? this.tenants.get(this.otherAs)! : t;
      return answer(200, {
        tenant_id: p.id, mode: p.mode, manager: p.manager, state: p.state, version: 1, db_server_id: "server-1",
        database_name: p.database, schema_name: p.schema ?? null,
      });
    }
    if (t.suspended) return problem(409, "tenant-suspended");
    if (t.state !== "ready" && t.state !== "provisioned") return problem(409, "conflict");
    const user = String(init.body ?? "").includes('"migrate"') ? t.owner : t.user;
    return answer(200, {
      host: this.admin.hostname, port: Number(this.admin.port || 5432), sslmode: "disable", database: t.database,
      user, password: this.passwords.get(user), mode: t.mode,
      ...(t.schema ? { search_path: t.schema } : {}), ...(t.limit ? { connection_limit: t.limit } : {}),
      expires_at: new Date(Date.now() + 3_600_000).toISOString(),
    });
  }
}
