// SPDX-License-Identifier: Apache-2.0
// Session stores: the one in memory, and the one over PostgreSQL that the README shows (it is not part of the package).

import assert from "node:assert/strict";
import { after, before, describe, it } from "node:test";

import pg from "pg";

import { memoryStore, type SessionStore } from "../src/signin/index.js";

const url = process.env["MATURA_TEST_DATABASE_URL"];
const TABLE = "signin_session";

// as in the README
function postgresStore(pool: pg.Pool, lockPool: pg.Pool): SessionStore {
  return {
    get: async (id) => (await pool.query(`SELECT contents FROM ${TABLE} WHERE id = $1 AND until > now()`, [id])).rows[0]?.contents,
    set: (id, sid, contents, ttl) => pool.query(
      `INSERT INTO ${TABLE} (id, sid, contents, until) VALUES ($1, $2, $3, now() + $4 * interval '1 second')
       ON CONFLICT (id) DO UPDATE SET sid = excluded.sid, contents = excluded.contents, until = excluded.until`,
      [id, sid, contents, ttl]),
    delete: (id) => pool.query(`DELETE FROM ${TABLE} WHERE id = $1`, [id]),
    deleteBySid: (sid) => pool.query(`DELETE FROM ${TABLE} WHERE sid = $1`, [sid]),
    lock: async (id) => {
      const c = await lockPool.connect();
      try {
        await c.query("SELECT pg_advisory_lock(hashtextextended($1, 0))", [id]);
      } catch (err) {
        c.release(true);
        throw err;
      }
      return () => c.release(true); // closing the connection ends the lock, as does a process that stops
    },
  };
}

for (const kind of ["memory", "postgresql"] as const) {
  describe(`session store: ${kind}`, { skip: kind === "postgresql" && !url ? "MATURA_TEST_DATABASE_URL is not set" : false }, () => {
    let store: SessionStore;
    const schema = `signin_${process.pid}`;
    const pools: pg.Pool[] = [];
    before(async () => {
      if (kind === "memory") return void (store = memoryStore());
      const make = () => new pg.Pool({ connectionString: url, max: 2, options: `-c search_path=${schema}` });
      pools.push(make(), make());
      await pools[0]!.query(`CREATE SCHEMA ${schema}`);
      await pools[0]!.query(`CREATE TABLE ${TABLE} (id text PRIMARY KEY, sid text NOT NULL, contents text NOT NULL, until timestamptz NOT NULL)`);
      store = postgresStore(pools[0]!, pools[1]!);
    });
    after(async () => {
      if (pools.length) await pools[0]!.query(`DROP SCHEMA ${schema} CASCADE`);
      for (const p of pools) await p.end();
    });

    it("keeps, replaces, ends and deletes sessions", async () => {
      await store.set("a", "s1", "one", 60);
      await store.set("a", "s1", "two", 60);
      await store.set("b", "s1", "b", 60);
      await store.set("c", "s2", "c", 60);
      await store.set("d", "s2", "d", 0);
      assert.equal(await store.get("a"), "two");
      assert.ok(!(await store.get("d")));
      assert.ok(!(await store.get("x")));
      await store.deleteBySid("s1");
      assert.ok(!(await store.get("a")) && !(await store.get("b")));
      assert.equal(await store.get("c"), "c");
      await store.delete("c");
      assert.ok(!(await store.get("c")));
    });

    it("locks one session at a time", async () => {
      const order: string[] = [];
      const run = async (id: string, name: string) => {
        const release = await store.lock(id);
        order.push(`${name}+`);
        await new Promise((r) => setTimeout(r, 40));
        order.push(`${name}-`);
        await release();
      };
      await Promise.all([run("a", "1"), run("a", "2"), run("a", "3")]);
      assert.deepEqual(order.map((o) => o[1]), ["+", "-", "+", "-", "+", "-"]);
      order.length = 0;
      await Promise.all([run("a", "1"), run("b", "2")]);
      assert.deepEqual(order.map((o) => o[1]), ["+", "+", "-", "-"]);
    });
  });
}
