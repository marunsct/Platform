// SPDX-License-Identifier: Apache-2.0
// TenantClients and the contract tables against the real placement API and the storage the provisioner made. It runs
// only under scripts/e2e-routing.sh, which makes the app and its tenants (scripts/e2e_sdk_routing.py).
import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { describe, it } from "node:test";
import { setTimeout as sleep } from "node:timers/promises";

import pg from "pg";

import {
  Contract, MaturaAPI, Principal, Sync, TenantClients, TenantNotReady, TenantSuspended, type MaturaEvent,
  type TenantDb,
} from "../src/index.js";

interface World {
  url: string;
  app: string;
  client_id: string;
  secret: string;
  tenants: Record<"shared" | "schema" | "database", [string, string]>;
  operator: Record<string, string>;
}

const raw = process.env["MATURA_ROUTING_E2E"];
const MODES = ["shared", "schema", "database"] as const;

describe("tenantClient against a real maturad", { skip: raw ? false : "run scripts/e2e-routing.sh" }, () => {
  it("routes, isolates, suspends and resumes", { timeout: 240_000 }, async () => {
    const w = JSON.parse(raw!) as World;
    const api = new MaturaAPI({ baseUrl: w.url, clientId: w.client_id, clientSecret: w.secret });
    const tenants = new TenantClients({ api, app: w.app, Pool: pg.Pool, max: 1, sharedMax: 1 });
    const act = async (tenant: string, action: string): Promise<void> => {
      const res = await fetch(`${w.url}/admin/v1/tenants/${tenant}:${action}`, {
        method: "POST", headers: { ...w.operator, "content-type": "application/json" },
        body: JSON.stringify({ reason: "routing check" }),
      });
      assert.equal(res.status, 200, await res.text());
    };
    const bodies = async (db: TenantDb): Promise<string[]> =>
      (await db.query<{ body: string }>("SELECT body FROM note ORDER BY id")).rows.map((r) => r.body);
    const mine = async (tid: string): Promise<void> => {
      assert.deepEqual(await tenants.tenantClient(tid, bodies), [`of ${tid}`], "CROSSED");
    };
    let owner: pg.Pool | undefined;
    try {
      for (const mode of MODES) {
        for (const tid of w.tenants[mode]) {
          await tenants.tenantClient(tid, (db) =>
            db.query("INSERT INTO note (tenant_id, body) VALUES ($1, $2)", [tid, `of ${tid}`]));
        }
      }
      const all = MODES.flatMap((m) => w.tenants[m]);
      await Promise.all([...all, ...all, ...all].map(mine));
      for (const mode of MODES) {
        for (const tid of w.tenants[mode]) {
          // unqualified: pg_trgm's function and operator resolve through the search_path
          const row = (await tenants.tenantClient(tid, (db) => db.query<Record<string, unknown>>(
            "SELECT similarity(body, body) AS score, body % body AS matches, current_schema() AS schema, "
            + "current_database() AS database FROM note"))).rows[0]!;
          const schema = String(row["schema"]);
          const database = String(row["database"]);
          const routed = {
            shared: schema === "public" && database === `${w.app}_shared`,
            schema: schema.startsWith("t_") && database === `${w.app}_bridge`,
            database: schema === "public" && database.startsWith(`${w.app}_t_`),
          }[mode];
          assert.deepEqual([Number(row["score"]), row["matches"], routed], [1, true, true], `${mode}: ${database}/${schema}`);
        }
      }

      // shared mode: the owner role applies the feed, the runtime role writes a new user's rows from the token
      const [one, two] = w.tenants.shared;
      const c = await api.credentials(w.app, one, "migrate");
      owner = new pg.Pool({
        host: String(c["host"]), port: Number(c["port"]), database: String(c["database"]), user: String(c["user"]),
        password: String(c["password"]), ssl: false,
      });
      const pool = owner;
      const contract = new Contract("postgresql");
      await contract.create(pool, { rls: true });
      const sync = new Sync({
        api, app: w.app, contract,
        transaction: async (fn) => {
          const client = await pool.connect();
          try {
            await client.query("BEGIN");
            const out = await fn(client);
            await client.query("COMMIT");
            return out;
          } catch (err) {
            await client.query("ROLLBACK");
            throw err;
          } finally {
            client.release();
          }
        },
      });
      await sync.catchUp();
      assert.equal((await pool.query("SELECT count(*)::int AS n FROM matura_tenant")).rows[0].n, 6);
      const newcomer = Principal.fromClaims({ sub: randomUUID(), tid: one, email: "new@example.test" });
      for (let i = 0; i < 2; i++) await tenants.tenantClient(newcomer, (db) => contract.applyPrincipal(db, newcomer));
      const sees = async (tid: string): Promise<number> => (await tenants.tenantClient(tid, (db) =>
        db.query("SELECT 1 FROM matura_user WHERE id = $1", [newcomer.userId]))).rows.length;
      assert.deepEqual([await sees(one), await sees(two)], [1, 0]);

      let cursor = String((await api.snapshot(w.app)).cursor);
      const events = async (): Promise<void> => {
        const page = await api.changes(w.app, cursor);
        for (const e of page.items ?? []) tenants.handleEvent(e as MaturaEvent);
        cursor = String(page.next_cursor);
      };
      for (const mode of MODES) {
        const [tid, neighbour] = w.tenants[mode];
        await act(tid, "suspend");
        await events();
        await assert.rejects(mine(tid), TenantSuspended, `${mode}: a suspended tenant`);
        await mine(neighbour);
        if (mode !== "shared") await sleep(4_000); // for the provisioner to disable the role and end its sessions
        await act(tid, "resume");
        await events();
        // from the moment of resuming, a caller sees "not yet" or its data, never a failed login
        const until = Date.now() + 60_000;
        for (;;) {
          try {
            await mine(tid);
            break;
          } catch (err) {
            if (!(err instanceof TenantNotReady || err instanceof TenantSuspended) || Date.now() > until) throw err;
            await sleep(50);
          }
        }
      }
    } finally {
      await tenants.close();
      await owner?.end();
    }
  });
});
