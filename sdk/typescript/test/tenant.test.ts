// SPDX-License-Identifier: Apache-2.0
// The cross-tenant suite (spec DP-7, plan 24 A6): the same code against shared, schema and database tenants on a real
// PostgreSQL. No cached connection or credential may serve another tenant.
import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { after, afterEach, before, beforeEach, describe, it } from "node:test";
import { setTimeout as sleep } from "node:timers/promises";

import pg from "pg";

import {
  MaturaAPIError, NoTenant, Principal, RoutingError, RuntimeRoleError, TenantClients, TenantNotReady, TenantSuspended, tenantProblem,
  type TenantClientsOptions, type TenantDb,
} from "../src/index.js";
import { FakeMatura, adminUrl, type FakeTenant, type Mode } from "./fake-matura.js";

const MODES: Mode[] = ["shared", "schema", "database"];
const WHO = "SELECT current_setting('matura.tenant_id') AS tenant, current_database() AS database, current_user AS usr, "
  + "current_schema() AS schema, current_setting('application_name') AS application, pg_backend_pid() AS pid";

const bodies = async (db: TenantDb): Promise<string[]> =>
  (await db.query<{ body: string }>("SELECT body FROM note ORDER BY id")).rows.map((r) => r.body); // no tenant in it

describe("tenantClient", { skip: adminUrl ? false : "MATURA_TEST_DATABASE_URL is not set" }, () => {
  let fake: FakeMatura;
  const by = {} as Record<Mode, [FakeTenant, FakeTenant]>;
  let all: FakeTenant[] = [];
  let made: TenantClients[] = [];
  let clock = 0;
  const warnings: string[] = [];

  before(async () => {
    fake = new FakeMatura();
    for (const m of MODES) by[m] = [await fake.tenant(m), await fake.tenant(m)];
    all = MODES.flatMap((m) => by[m]);
  });
  after(() => fake?.drop());
  beforeEach(() => {
    fake.reset();
    clock = 0;
  });
  afterEach(async () => {
    await Promise.all(made.map((c) => c.close()));
    made = [];
  });

  function clients(options: Partial<TenantClientsOptions> = {}): TenantClients {
    const c = new TenantClients({
      api: fake.api, app: fake.app, Pool: pg.Pool, now: () => Date.now() + clock,
      onWarning: (m) => warnings.push(m), ...options,
    });
    made.push(c);
    return c;
  }

  const rows = (c: TenantClients, t: FakeTenant | string): Promise<string[]> =>
    c.tenantClient(typeof t === "string" ? t : t.id, bodies);

  /** A transaction for the tenant that checks it is the tenant's in every respect. */
  async function check(c: TenantClients, t: FakeTenant): Promise<void> {
    await c.tenantClient(t.id, async (db) => {
      const w = (await db.query<Record<string, unknown>>(WHO)).rows[0]!;
      assert.deepEqual(
        [w["tenant"], w["database"], w["usr"], w["schema"], w["application"]],
        [t.id, t.database, t.user, t.schema ?? "public", `${fake.app}:${t.id}`.slice(0, 63)], "CROSSED");
      assert.deepEqual(await bodies(db), [`of ${t.id}`], "CROSSED");
    });
  }

  const pid = async (db: TenantDb): Promise<number> =>
    (await db.query<{ pid: number }>("SELECT pg_backend_pid() AS pid")).rows[0]!.pid;

  it("serves each tenant its own data in every mode", async () => {
    const c = clients({ max: 1, sharedMax: 1 });
    for (let i = 0; i < 3; i++) for (const t of all) await check(c, t);
    for (const t of all) assert.equal(fake.asked("credentials", t.id), 1);
    assert.equal(c.poolCount, 5, "one pool for the shared tenants and one for each other");
  });

  it("finds the app's extensions in every mode", async () => {
    const c = clients();
    for (const m of MODES) {
      const t = by[m][0];
      await fake.run(t.database, ["SET search_path = public", "CREATE EXTENSION IF NOT EXISTS pg_trgm"]);
      if (m === "schema") {
        await fake.run(t.database, [`GRANT USAGE ON SCHEMA public TO ${t.user}`,
          `ALTER ROLE ${t.user} IN DATABASE ${t.database} SET search_path = ${t.schema}, public`]);
      }
      const row = (await c.tenantClient(t.id, (db) => db.query<Record<string, unknown>>(
        "SELECT similarity('abc', 'abc') AS score, current_schema() AS schema, "
        + "has_schema_privilege('public', 'CREATE') AS may_create"))).rows[0]!;
      assert.equal(Number(row["score"]), 1, m);
      if (m === "schema") assert.deepEqual([row["schema"], row["may_create"]], [t.schema, false]);
    }
  });

  it("scopes to the principal's tenant, user and workspace", async () => {
    const c = clients();
    const [a] = by.shared;
    const p = Principal.fromClaims({ sub: "u1", tid: a.id.toUpperCase(), wid: "w1" });
    const settings = await c.tenantClient(p, async (db) => (await db.query(
      "SELECT current_setting('matura.tenant_id') AS t, current_setting('matura.user_id') AS u, "
      + "current_setting('matura.workspace_id') AS w")).rows[0]);
    assert.deepEqual(settings, { t: a.id, u: "u1", w: "w1" });
    for (const who of [null, "", "x", `${a.id}:ready`, Principal.fromClaims({ sub: "u1" })]) {
      await assert.rejects(c.tenantClient(who, bodies), NoTenant);
    }
  });

  it("cannot reach another tenant's data", async () => {
    const c = clients();
    for (const mode of MODES) {
      const [a, b] = by[mode];
      const read = await c.tenantClient(a.id, async (db) =>
        (await db.query("SELECT body FROM note WHERE tenant_id = $1", [b.id])).rows);
      assert.deepEqual(read, []);
      await assert.rejects(c.tenantClient(a.id, (db) =>
        db.query("INSERT INTO note (tenant_id, body) VALUES ($1, 'from a')", [b.id])), /row-level security/);
      await check(c, b);
    }
    const [a, b] = by.schema;
    await assert.rejects(c.tenantClient(a.id, (db) => db.query(`SELECT * FROM ${b.schema}.note`)), /permission denied/);
  });

  it("leaves nothing of a tenant on a connection for the next", async () => {
    const c = clients({ sharedMax: 1 });
    const [a, b] = by.shared;
    // the provisioner gives the shared runtime role no temporary tables; an app that grants them must be safe too
    await fake.run(null, [`GRANT TEMPORARY ON DATABASE ${a.database} TO ${a.user}`]);
    const first = await c.tenantClient(a.id, async (db) => {
      for (const s of [
        "CREATE TEMPORARY TABLE scratch AS SELECT body FROM note",
        "DECLARE held CURSOR WITH HOLD FOR SELECT body FROM note",
        `SELECT set_config('matura.tenant_id', '${a.id}', false)`,
        "SELECT set_config('app.cache', 'secret of a', false)",
        "SET statement_timeout = '1234ms'", "LISTEN tenant_a", "SELECT pg_advisory_lock(4711)",
      ]) await db.query(s);
      return pid(db);
    });
    await c.tenantClient(b.id, async (db) => {
      const r = (await db.query(
        "SELECT to_regclass('pg_temp.scratch')::text AS scratch, "
        + "(SELECT count(*) FROM pg_cursors WHERE name = 'held')::int AS cursors, "
        + "coalesce(current_setting('app.cache', true), '') AS cache, current_setting('statement_timeout') AS timeout, "
        + "(SELECT count(*) FROM pg_listening_channels())::int AS listens, (SELECT count(*) FROM pg_locks "
        + "WHERE locktype = 'advisory' AND pid = pg_backend_pid())::int AS locks")).rows[0];
      assert.deepEqual(r, { scratch: null, cursors: 0, cache: "", timeout: "0", listens: 0, locks: 0 });
      assert.equal(await pid(db), first, "the clean connection is reused");
    });
    // a session-level setting made after ending the transaction by hand does not survive either
    await c.tenantClient(a.id, (db) => db.query(`COMMIT; SET matura.tenant_id = '${a.id}'`));
    await check(c, b);
  });

  it("serves the next tenant correctly after errors", async () => {
    const c = clients({ max: 1, sharedMax: 1 });
    for (const mode of MODES) {
      const [a, b] = by[mode];
      const write = (db: TenantDb) => db.query("INSERT INTO note (tenant_id, body) VALUES ($1, 'never')", [a.id]);
      const failures: [RegExp, (db: TenantDb) => Promise<unknown>][] = [
        [/division by zero/, (db) => db.query("SELECT 1/0")],
        [/handler failed/, async (db) => { await write(db); throw new Error("handler failed"); }],
        [/rolled back/, async (db) => { await write(db); await db.query("SELECT 1/0").catch(() => {}); }],
        [/terminat/, (db) => db.query("SELECT pg_terminate_backend(pg_backend_pid())")],
        [/one failed/, async (db) => {
          await write(db);
          await Promise.all([db.query("SELECT pg_sleep(0.05)"), Promise.reject(new Error("one failed"))]);
        }],
      ];
      for (const [message, fn] of failures) {
        await assert.rejects(c.tenantClient(a.id, fn), message);
        await check(c, b);
        await check(c, a); // nothing of the failed transaction was committed
      }
    }
  });

  it("refuses a handle kept after its transaction", async () => {
    const c = clients({ sharedMax: 1 });
    const [a, b] = by.shared;
    let kept: TenantDb | undefined;
    let late: Promise<unknown> | undefined;
    await c.tenantClient(a.id, async (db) => {
      kept = db;
      late = sleep(50).then(() => db.query("SELECT body FROM note"));
      late.catch(() => {});
    });
    await c.tenantClient(b.id, async (db) => {
      await assert.rejects(kept!.query("SELECT body FROM note"), /has ended/);
      await assert.rejects(late!, /has ended/);
      assert.deepEqual(await bodies(db), [`of ${b.id}`]);
    });
  });

  it("closes an aborted connection and leaves other transactions alone", async () => {
    const c = clients({ max: 1, sharedMax: 1 });
    for (const mode of MODES) {
      const [a, b] = by[mode];
      for (const during of ["query", "handler"]) {
        const abort = new AbortController();
        let first = 0;
        let kept: TenantDb | undefined;
        const running = c.tenantClient(a.id, async (db) => {
          kept = db;
          first = await pid(db);
          await db.query("INSERT INTO note (tenant_id, body) VALUES ($1, 'never')", [a.id]);
          setTimeout(() => abort.abort(new Error("gave up")), 50);
          if (during === "query") await db.query("SELECT pg_sleep(30)");
          else await sleep(200);
        }, { signal: abort.signal });
        await assert.rejects(running, /gave up/);
        await assert.rejects(kept!.query("SELECT 1"), /has ended/);
        await check(c, b);
        await check(c, a);
        assert.notEqual(await c.tenantClient(a.id, pid), first, "the aborted connection was used again");
      }
      // aborted at random moments: while asking maturad, connecting, querying or committing
      for (let i = 0; i < 40; i++) {
        if (i % 4 === 0) c.invalidate(a.id);
        const t = by[mode][i % 2]!;
        const abort = new AbortController();
        const timer = setTimeout(() => abort.abort(new Error("gave up")), Math.random() * 8);
        try {
          assert.deepEqual(await c.tenantClient(t.id, bodies, { signal: abort.signal }), [`of ${t.id}`]);
        } catch (err) {
          assert.match(String(err), /gave up/);
        }
        clearTimeout(timer);
        await check(c, by[mode][(i + 1) % 2]!);
      }
      // aborted while waiting for the pool's only connection
      let unblock!: () => void;
      const blocking = c.tenantClient(a.id, () => new Promise<void>((resolve) => (unblock = resolve)));
      await sleep(50);
      await assert.rejects(c.tenantClient(a.id, bodies, { signal: AbortSignal.timeout(50) }), { name: "TimeoutError" });
      unblock();
      await blocking;
      await check(c, a);
    }
  });

  it("never crosses tenants under concurrent use", async () => {
    // more tenants than pools allowed, few connections: eviction and waiting happen all the time
    const c = clients({ maxPools: 2, max: 1, sharedMax: 2, maxAgeMs: 20 });
    const work = Array.from({ length: 240 }, (_, i) => all[(i * 7 + (i % 5)) % all.length]!);
    let next = 0;
    await Promise.all(Array.from({ length: 12 }, async () => {
      for (let i = next++; i < work.length; i = next++) {
        if (i % 13 === 0) c.invalidate(work[i]!.id);
        await check(c, work[i]!);
      }
    }));
    assert.ok(c.poolCount <= 2, `${c.poolCount} pools kept`);
  });

  it("keeps a pool in use when it evicts", async () => {
    const c = clients({ maxPools: 1, max: 2 });
    const [a, b] = by.database;
    await c.tenantClient(a.id, async (db) => {
      await check(c, b);
      assert.deepEqual(await bodies(db), [`of ${a.id}`]);
    });
    assert.equal(c.poolCount, 1);
  });

  it("refuses a suspended tenant at once on its event, else within maxAge", async () => {
    const c = clients({ maxAgeMs: 30_000 });
    for (const mode of MODES) {
      const [a, b] = by[mode];
      await check(c, a);
      await check(c, b);
      a.suspended = true;
      await check(c, a); // no event yet
      c.handleEvent({ type: "matura.tenant.suspended", data: { object: "tenant", version: 1, tenant: { id: a.id } } });
      for (let i = 0; i < 2; i++) {
        await assert.rejects(check(c, a), (err: unknown) => {
          assert.ok(err instanceof TenantSuspended && err.cause instanceof MaturaAPIError && err.cause.status === 409);
          assert.equal(tenantProblem(err)!.status, 403);
          assert.match(tenantProblem(err)!.body, /"urn:matura:problem:tenant-suspended"/);
          return true;
        });
      }
      await check(c, b);
      a.suspended = false;
      await assert.rejects(check(c, a), TenantSuspended, "the refusal is remembered for a moment");
      clock += 6_000; // no event says that it is back
      await check(c, a);
      a.suspended = true;
      clock += 31_000;
      await assert.rejects(check(c, a), TenantSuspended);
      a.suspended = false;
    }
  });

  it("answers tenant-not-ready without asking for credentials", async () => {
    const c = clients();
    const [a] = by.database;
    for (const state of ["requested", "provisioned", "migrating", "failed", "retiring", "deleted"]) {
      c.invalidate(a.id);
      a.state = state;
      await assert.rejects(rows(c, a), (err: unknown) => {
        assert.ok(err instanceof TenantNotReady && err.state === state);
        const p = tenantProblem(err)!;
        assert.deepEqual([p.status, p.headers["retry-after"]], [503, "5"]);
        assert.match(p.body, /"urn:matura:problem:tenant-not-ready"/);
        return true;
      });
    }
    assert.equal(fake.asked("credentials", a.id), 0);
    await assert.rejects(rows(c, randomUUID()), TenantNotReady);
    a.state = "ready";
    clock += 6_000;
    await check(c, a);
    a.manager = "app";
    c.invalidate(a.id);
    await assert.rejects(rows(c, a), RoutingError);
    assert.equal(tenantProblem(new Error("other")), null);
  });

  it("uses only what it holds, until it expires, while maturad is away", async () => {
    const c = clients({ maxAgeMs: 10_000 });
    const [a, b] = by.database;
    await check(c, a);
    fake.down = true;
    clock += 11_000;
    await check(c, a);
    assert.match(warnings.at(-1)!, /using those held/);
    await assert.rejects(rows(c, b), TypeError); // nothing of a's for b
    clock += 3_600_000;
    await assert.rejects(rows(c, a), TypeError);
  });

  it("does not keep an answer that predates an invalidation, nor another tenant's", async () => {
    const c = clients();
    const [a, b] = by.database;
    let raced = false;
    fake.before = (what) => {
      if (what !== "credentials") return;
      if (!raced) {
        raced = true;
        c.invalidate(a.id);
      } else a.suspended = true;
    };
    await assert.rejects(rows(c, a), TenantSuspended);
    fake.before = undefined;
    a.suspended = false;
    c.invalidate(a.id);
    fake.otherAs = b.id;
    await assert.rejects(rows(c, a), /another tenant/);
    fake.otherAs = undefined;
    c.invalidate(a.id);
    await check(c, a);
  });

  it("asks once for concurrent callers, and one giving up does not fail the others", async () => {
    const c = clients();
    const [a] = by.database;
    let open!: () => void;
    const gate = new Promise<void>((resolve) => (open = resolve));
    fake.before = () => gate;
    const abort = new AbortController();
    const first = c.tenantClient(a.id, bodies, { signal: abort.signal });
    const second = rows(c, a);
    abort.abort(new Error("gave up"));
    await assert.rejects(first, /gave up/);
    open();
    assert.deepEqual(await second, [`of ${a.id}`]);
    assert.equal(fake.asked("credentials", a.id), 1);
  });

  it("asks again for a password the server refuses, in every mode, before the work runs", async () => {
    // Matura changes a password in place and says nothing (spec §7.4); one-use connections force a new one each time
    const c = clients({ maxAgeMs: 3_600_000, poolConfig: { maxUses: 1 } });
    for (const mode of MODES) {
      const [a, b] = by[mode];
      await check(c, a);
      const asked = fake.asked("credentials", a.id);
      for (let i = 0; i < 2; i++) {
        await fake.rotate(a);
        await check(c, a);
      }
      assert.ok(fake.asked("credentials", a.id) > asked, mode);
      await check(c, b); // shared mode: the other tenant held the old password too
    }
  });

  it("opens a new pool for a new password, and none once closed", async () => {
    const c = clients();
    const [, a] = by.database;
    await check(c, a);
    await fake.rotate(a);
    c.invalidate(a.id);
    await check(c, a);
    assert.equal(c.poolCount, 1);
    await c.close();
    await assert.rejects(rows(c, a), /closed/);
  });

  it("asks once about a tenant that is refused, however many requests come", async () => {
    const c = clients();
    const [suspended] = by.shared;
    const [unready] = by.database;
    suspended.suspended = true;
    unready.state = "provisioned";
    const hundred = async (t: FakeTenant, want: typeof TenantSuspended | typeof TenantNotReady): Promise<void> => {
      await Promise.all(Array.from({ length: 100 }, () => assert.rejects(rows(c, t), want)));
      for (let i = 0; i < 5; i++) await assert.rejects(rows(c, t), want);
    };
    await hundred(suspended, TenantSuspended);
    await hundred(unready, TenantNotReady);
    assert.deepEqual([fake.asked("credentials", suspended.id), fake.asked("placement", unready.id)], [1, 1]);
    clock += 6_000;
    await hundred(suspended, TenantSuspended);
    assert.equal(fake.asked("credentials", suspended.id), 2);
    suspended.suspended = false;
    c.invalidate(suspended.id); // as its event does
    await check(c, suspended);
  });

  it("renews credentials beside the callers, also when maturad hangs", async () => {
    const c = clients();
    const [a] = by.shared;
    await check(c, a);
    let release!: () => void;
    const hang = new Promise<void>((resolve) => (release = resolve));
    fake.before = () => hang;
    try {
      const within = async (limit: number): Promise<void> => {
        const started = Date.now();
        await Promise.race([check(c, a), sleep(5_000, undefined, { ref: false })]);
        assert.ok(Date.now() - started <= limit, `a transaction took ${Date.now() - started} ms, want at most ${limit}`);
      };
      clock += 50_000; // younger than maxAge, and due for a refresh
      for (let i = 0; i < 20; i++) await within(500);
      assert.equal(fake.asked("placement", a.id), 2, "the first question and one refresh");
      clock += 20_000; // older than maxAge: the first waits a moment, the others not at all
      await within(1_600);
      await within(500);
      a.suspended = true; // what the refresh brings then holds
    } finally {
      release();
    }
    for (const end = Date.now() + 5_000; ; await sleep(10)) {
      const err = await check(c, a).then(() => undefined, (e: unknown) => e);
      if (err instanceof TenantSuspended) break;
      assert.ok(Date.now() < end, "still served after the refresh said it is suspended");
    }
  });

  it("stays within the connection limit, and answers 503 when there is no connection", async () => {
    const [a] = by.database;
    /** Sets the role's limit once the server has let go of the connections closed before. */
    const limit = async (n: number): Promise<void> => {
      const admin = new pg.Client({ connectionString: adminUrl });
      await admin.connect();
      const open = async (): Promise<number> =>
        (await admin.query("SELECT count(*)::int AS n FROM pg_stat_activity WHERE usename = $1", [a.user])).rows[0].n;
      while (n > 0 && (await open()) > 0) await sleep(10);
      await admin.end();
      await fake.run(null, [`ALTER ROLE ${a.user} CONNECTION LIMIT ${n}`]);
      if (n > 0) a.limit = n;
    };
    const busy = async (c: TenantClients): Promise<unknown[]> => (await Promise.allSettled(Array.from({ length: 6 }, () =>
      c.tenantClient(a.id, (db) => db.query("SELECT pg_sleep(0.05)"))))).flatMap((r) => r.status === "rejected" ? [r.reason] : []);
    const refused = async (p: Promise<unknown>, code?: string): Promise<void> => {
      await assert.rejects(p, (err: unknown) => {
        assert.ok(err instanceof TenantNotReady, String(err));
        const answer = tenantProblem(err)!;
        assert.deepEqual([answer.status, answer.headers["retry-after"]], [503, "5"]);
        assert.ok(err.cause, "the reason is lost");
        if (code) assert.equal((err.cause as { code?: string }).code, code);
        return true;
      });
    };
    try {
      await limit(2);
      const one = clients();
      assert.deepEqual(await busy(one), []);
      // another process that does not know of this one takes the third connection
      await refused(clients().tenantClient(a.id, async () => {}), "53300");
      await one.close();
      // two processes share a limit of 4: each has 2
      await limit(4);
      const pair = [clients({ replicas: 2 }), clients({ replicas: 2 })];
      assert.deepEqual((await Promise.all(pair.map(busy))).flat(), []);
      await Promise.all(pair.map((c) => c.close()));
      // no connection comes free in time; a caller that gives up first gets its own reason
      for (const wait of [{ acquireTimeoutMs: 100 }, { poolConfig: { connectionTimeoutMillis: 100 } }]) {
        const short = clients({ max: 1, ...wait });
        await short.tenantClient(a.id, async () => {
          await refused(short.tenantClient(a.id, async () => {}));
          await assert.rejects(short.tenantClient(a.id, async () => {}, { signal: AbortSignal.timeout(20) }), { name: "TimeoutError" });
        });
        await check(short, a);
        await short.close();
      }
    } finally {
      await limit(-1);
    }
  });

  it("closes a tenant's own pool after a minute without use, the shared one after ten", async () => {
    const c = clients();
    for (const t of all) await check(c, t);
    clock += 61_000;
    await check(c, by.schema[0]);
    assert.equal(c.poolCount, 2, "the shared one and the one just used");
    clock += 660_000;
    await check(c, by.schema[0]);
    assert.equal(c.poolCount, 1, "the one just used");
    const set = clients({ idleMs: 30_000 });
    for (const t of all) await check(set, t);
    clock += 31_000;
    await check(set, by.schema[0]);
    assert.equal(set.poolCount, 1, "idleMs applies to every pool");
  });

  it("says once when row-level security does not bind the shared role", async () => {
    const [shared] = by.shared;
    const logged = async (allowOwnerRole: boolean): Promise<number> => {
      const errors: unknown[] = [];
      const c = clients({ sharedMax: 1, allowOwnerRole, onWarning: (_m, err) => errors.push(err) });
      for (const t of [by.schema[0], shared, shared]) await c.tenantClient(t.id, (db) => db.query("SELECT 1"));
      return errors.filter((e) => e instanceof RuntimeRoleError).length;
    };
    assert.equal(await logged(false), 0);
    try {
      await fake.run(null, [`ALTER ROLE ${shared.user} BYPASSRLS`]);
      assert.equal(await logged(false), 1);
      assert.equal(await logged(true), 0);
    } finally {
      await fake.run(null, [`ALTER ROLE ${shared.user} NOBYPASSRLS`]);
    }
  });
});
