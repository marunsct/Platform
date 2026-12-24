// SPDX-License-Identifier: Apache-2.0
// TenantClients and the contract tables against the real placement API and the storage the provisioner made. It runs
// only under scripts/e2e-routing.sh, which makes the app and its tenants (scripts/e2e_sdk_routing.py).
import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { describe, it } from "node:test";
import { setTimeout as sleep } from "node:timers/promises";

import pg from "pg";

import {
  Contract, MaturaAPI, Principal, TenantClients, TenantNotReady, TenantSuspended, TenantSync, type MaturaEvent,
  type TenantDb,
} from "../src/index.js";

interface World {
  url: string;
  app: string;
  client_id: string;
  secret: string;
  tenants: Record<"shared" | "schema" | "database", [string, string]>;
  operator: Record<string, string>;
  /** The server's administrator. */
  postgres: string;
  /** maturad's database, to make a password change due. */
  control: string;
}

const raw = process.env["MATURA_ROUTING_E2E"];
const MODES = ["shared", "schema", "database"] as const;

/** Have maturad replace every password of the app now, and wait until it has. */
async function rotate(w: World): Promise<void> {
  const client = new pg.Client({ connectionString: w.control });
  await client.connect();
  const mine = "app_id = (SELECT id FROM app WHERE slug = $1) AND state <> 'deleted'";
  try {
    await client.query(`UPDATE placement SET password_changed_at = now() - interval '1000 days' WHERE ${mine}`, [w.app]);
    const until = Date.now() + 60_000;
    for (;;) {
      const left = await client.query(`SELECT count(*)::int AS n FROM placement WHERE ${mine} AND `
        + "(pending_role_secret IS NOT NULL OR password_changed_at < now() - interval '1 day')", [w.app]);
      if (left.rows[0].n === 0) return;
      assert.ok(Date.now() < until, "the passwords were not replaced");
      await sleep(100);
    }
  } finally {
    await client.end();
  }
}

/**
 * A load through three password changes with no failed transaction (plan 24 A9). Credentials are trusted for an hour
 * and each connection serves three transactions, so each change is met by a refused login that TenantClients must
 * absorb.
 */
async function rotationLoad(w: World, api: MaturaAPI): Promise<void> {
  const tenants = new TenantClients({
    api, app: w.app, Pool: pg.Pool, max: 2, sharedMax: 3, maxAgeMs: 3_600_000, poolConfig: { maxUses: 3 },
    onWarning: () => {},
  });
  const all = MODES.flatMap((m) => w.tenants[m]);
  let done = 0;
  let running = true;
  const failures: string[] = [];
  const worker = async (tid: string): Promise<void> => {
    while (running) {
      try {
        const n = await tenants.tenantClient(tid, async (db) =>
          (await db.query("SELECT 1 FROM note WHERE body = $1", [`of ${tid}`])).rows.length);
        assert.equal(n, 1);
        done++;
      } catch (err) {
        failures.push(`${tid}: ${String(err)}`);
      }
      await sleep(10);
    }
  };
  const load = all.flatMap((t) => [worker(t), worker(t)]);
  try {
    for (let i = 0; i < 3; i++) {
      const held = String((await api.credentials(w.app, all.at(-1)!))["password"]);
      await sleep(1_000);
      await rotate(w);
      await sleep(2_000);
      assert.notEqual(String((await api.credentials(w.app, all.at(-1)!))["password"]), held);
    }
  } finally {
    running = false;
    await Promise.all(load);
    await tenants.close();
  }
  assert.deepEqual([failures.slice(0, 3), failures.length, done > 100], [[], 0, true], `${done} transactions`);
}

/**
 * TenantSync keeps each tenant's contract tables in that tenant's storage, and one storage that cannot be written
 * neither blocks the others nor loses its changes.
 */
async function directoryChecks(
  w: World, api: MaturaAPI, contract: Contract, act: (tenant: string, action: string) => Promise<void>,
): Promise<void> {
  const sync = new TenantSync({ api, app: w.app, contract, Client: pg.Client, retryAfterMs: 0, onWarning: () => {} });
  const all = MODES.flatMap((m) => w.tenants[m]);
  const column = async (tid: string, sql: string): Promise<string[]> => {
    const c = await api.credentials(w.app, tid, "migrate");
    const client = new pg.Client({
      host: String(c["host"]), port: Number(c["port"]), database: String(c["database"]), user: String(c["user"]),
      password: String(c["password"]), ssl: false,
    });
    await client.connect();
    try {
      if (c["search_path"]) await client.query(`SET search_path = "${String(c["search_path"])}"`);
      const res = await client.query({ text: sql, rowMode: "array" });
      return [...new Set(res.rows.map((r: unknown[]) => String(r[0])))].sort();
    } finally {
      await client.end();
    }
  };
  const has = async (tid: string, name: string): Promise<boolean> =>
    (await column(tid, "SELECT name FROM matura_workspace")).includes(name);
  const addWorkspace = async (tenant: string, name: string): Promise<void> => {
    const res = await fetch(`${w.url}/v1/tenants/${tenant}/workspaces`, {
      method: "POST", headers: { ...w.operator, "content-type": "application/json" }, body: JSON.stringify({ name }),
    });
    assert.equal(res.status, 201, await res.text());
  };
  const allowConnections = async (database: string, allowed: boolean): Promise<void> => {
    const client = new pg.Client({ connectionString: w.postgres });
    await client.connect();
    try {
      await client.query(`ALTER DATABASE "${database}" ALLOW_CONNECTIONS ${allowed}`);
      if (!allowed) {
        await client.query("SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE datname = $1", [database]);
      }
    } finally {
      await client.end();
    }
  };

  const first = await sync.catchUp();
  assert.deepEqual([first.failed, first.waiting, first.copied], [{}, {}, [...all].sort()]);
  for (const tid of all) {
    const mine = (w.tenants.shared as string[]).includes(tid) ? [...w.tenants.shared].sort() : [tid];
    for (const [table, id] of [["matura_tenant", "id"], ["matura_membership", "tenant_id"],
      ["matura_workspace", "tenant_id"]]) {
      assert.deepEqual(await column(tid, `SELECT ${id} FROM ${table}`), mine, `CROSSED: ${table} of ${tid}`);
    }
  }

  const unreachable = w.tenants.database[1];
  const asleep = w.tenants.schema[1];
  const database = String((await api.placement(w.app, unreachable))["database_name"]);
  await allowConnections(database, false);
  try {
    await addWorkspace(asleep, `before ${asleep}`);
    await act(asleep, "suspend");
    for (const tid of all) if (tid !== asleep) await addWorkspace(tid, `during ${tid}`);
    const r = await sync.catchUp();
    assert.ok(r.failed[unreachable], JSON.stringify(r));
    assert.match(r.waiting[asleep] ?? "", /tenant-suspended/);
    for (const tid of all) {
      if (tid !== unreachable && tid !== asleep) assert.ok(await has(tid, `during ${tid}`), `${tid} was held back`);
    }
  } finally {
    await allowConnections(database, true);
  }
  await act(asleep, "resume");
  const until = Date.now() + 60_000;
  let r = await sync.catchUp();
  while (Object.keys(r.failed).length || Object.keys(r.waiting).length) {
    assert.ok(Date.now() < until, JSON.stringify(r));
    await sleep(200);
    r = await sync.catchUp();
  }
  assert.deepEqual(r.copied, [], "replayed from the feed, not copied");
  assert.ok(await has(unreachable, `during ${unreachable}`) && await has(asleep, `before ${asleep}`), "lost");

  const cursor = String((await api.snapshot(w.app)).cursor);
  for (const tid of all) await addWorkspace(tid, `pushed ${tid}`);
  // a change just committed may not be in the feed yet, while maturad's relay is giving it its position
  let fed = await api.changes(w.app, cursor);
  for (let i = 0; i < 300 && fed.items.filter((e) => e.type === "matura.workspace.created").length < all.length; i++) {
    await sleep(200);
    fed = await api.changes(w.app, cursor);
  }
  for (const e of fed.items) {
    const pushed = await sync.apply(e);
    assert.deepEqual([pushed.failed, pushed.waiting], [{}, {}]);
  }
  for (const tid of all) assert.ok(await has(tid, `pushed ${tid}`), `the webhook for ${tid} did not arrive`);
  const after = await sync.catchUp();
  assert.deepEqual([after.failed, after.applied], [{}, 0]);
}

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

      // the contract tables of every tenant's storage, from the real snapshot and change feed
      const contract = new Contract("postgresql");
      await directoryChecks(w, api, contract, act);

      // shared mode: the runtime role writes a new user's rows from the token
      const [one, two] = w.tenants.shared;
      const newcomer = Principal.fromClaims({ sub: randomUUID(), tid: one, email: "new@example.test" });
      for (let i = 0; i < 2; i++) await tenants.tenantClient(newcomer, (db) => contract.applyPrincipal(db, newcomer));
      const sees = async (tid: string): Promise<number> => (await tenants.tenantClient(tid, (db) =>
        db.query("SELECT 1 FROM matura_user WHERE id = $1", [newcomer.userId]))).rows.length;
      assert.deepEqual([await sees(one), await sees(two)], [1, 0]);

      let cursor = String((await api.snapshot(w.app)).cursor);
      // reads on until something about the tenant came: an event made while maturad numbers others is on a later page
      const events = async (tid: string): Promise<void> => {
        for (let seen = false, tries = 0; !seen; tries++) {
          if (tries) {
            assert.ok(tries < 100, `no event about ${tid} came`);
            await new Promise((resolve) => setTimeout(resolve, 50));
          }
          const page = await api.changes(w.app, cursor);
          for (const e of (page.items ?? []) as MaturaEvent[]) {
            tenants.handleEvent(e);
            seen ||= (e as { tenantid?: string }).tenantid === tid;
          }
          cursor = String(page.next_cursor);
        }
      };
      for (const mode of MODES) {
        const [tid, neighbour] = w.tenants[mode];
        await act(tid, "suspend");
        await events(tid);
        await assert.rejects(mine(tid), TenantSuspended, `${mode}: a suspended tenant`);
        await mine(neighbour);
        if (mode !== "shared") await sleep(4_000); // for the provisioner to disable the role and end its sessions
        await act(tid, "resume");
        await events(tid);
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
      await rotationLoad(w, api);
    } finally {
      await tenants.close();
    }
  });
});
