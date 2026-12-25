// SPDX-License-Identifier: Apache-2.0
// The role table as a source of permissions, and the check of the database role in shared mode.
import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import { describe, it } from "node:test";

import pg from "pg";

import { RuntimeRoleError, checkRuntimeRole, rolePermissions } from "../src/index.js";
import { checkRoleOnce } from "../src/runtime-role.js";
import { contractDb } from "./helpers.js";

const adminUrl = process.env["MATURA_TEST_DATABASE_URL"];

describe("rolePermissions", () => {
  it("reads the role table and keeps it for 60 seconds", async () => {
    const { db, contract } = await contractDb();
    const role = (version: number, name: string, permissions: string[], typ = "updated") => db.transaction((x) => contract.apply(x, {
      type: `matura.app.role.${typ}`, data: { object: "app_role", version, app_role: { name, permissions } } }));
    let now = 1_000_000;
    let reads = 0;
    const source = rolePermissions((fn) => {
      reads++;
      return db.transaction(fn);
    }, { now: () => now });
    const read = () => source(["reader", "gone", "unknown"]);
    await role(1, "reader", ["note.read"]);
    await role(2, "gone", ["note.delete"], "deleted");
    assert.deepEqual(await Promise.all([read(), read()]), [["note.read"], ["note.read"]]);
    assert.equal(reads, 1);
    await role(3, "reader", ["note.read", "note.list"]);
    now += 59_000;
    assert.deepEqual(await read(), ["note.read"]); // from memory
    now += 1_000;
    assert.deepEqual(await read(), ["note.read", "note.list"]);
  });
});

describe("checkRuntimeRole", { skip: adminUrl ? false : "MATURA_TEST_DATABASE_URL is not set" }, () => {
  it("tells the roles row-level security does not bind", async () => {
    const id = randomBytes(6).toString("hex");
    const name = (kind: string) => `matura_${kind}_${id}`;
    const admin = new pg.Client({ connectionString: adminUrl! });
    await admin.connect();
    const pools: Record<string, pg.Pool> = {};
    let owner: pg.Client | undefined;
    try {
      await admin.query(`CREATE DATABASE ${name("db")}`);
      const at = (user?: string): string => {
        const url = new URL(adminUrl!);
        url.pathname = "/" + name("db");
        if (user) [url.username, url.password] = [user, "x"];
        return url.href;
      };
      owner = new pg.Client({ connectionString: at() });
      await owner.connect();
      for (const kind of ["runtime", "bypass", "owner", "member"]) {
        await owner.query(`CREATE ROLE ${name(kind)} LOGIN PASSWORD 'x' ${kind === "bypass" ? "BYPASSRLS" : ""}`);
        pools[kind] = new pg.Pool({ connectionString: at(name(kind)) });
      }
      pools["superuser"] = new pg.Pool({ connectionString: at() });
      for (const p of Object.values(pools)) p.on("error", () => {}).on("connect", (c) => c.on("error", () => {})); // the DROP below ends them
      await owner.query("CREATE TABLE matura_tenant (id uuid PRIMARY KEY)");
      await owner.query(`ALTER TABLE matura_tenant OWNER TO ${name("owner")}`);
      await owner.query(`GRANT ${name("owner")} TO ${name("member")}`);
      await checkRuntimeRole(pools["runtime"]!);
      for (const [kind, why] of [["superuser", /superuser/], ["bypass", /BYPASSRLS/], ["owner", /owns matura_tenant/],
        ["member", /owns matura_tenant/]] as const) {
        await assert.rejects(checkRuntimeRole(pools[kind]!), (e: unknown) => e instanceof RuntimeRoleError && why.test(e.message));
      }
      // what the tenant clients call: one report for each pool, and nothing is refused
      const reported: unknown[] = [];
      for (const kind of ["runtime", "owner", "owner"]) await checkRoleOnce(pools[kind]!, (_m, err) => reported.push(err));
      assert.equal(reported.length, 1);
    } finally {
      // the forced drop below can still meet a connection that is saying goodbye
      owner?.on("error", () => {});
      await Promise.all(Object.values(pools).map((p) => p.end()));
      await owner?.end();
      await admin.query(`DROP DATABASE IF EXISTS ${name("db")} WITH (FORCE)`);
      for (const kind of ["member", "owner", "bypass", "runtime"]) await admin.query(`DROP ROLE IF EXISTS ${name(kind)}`);
      await admin.end();
    }
  });
});
