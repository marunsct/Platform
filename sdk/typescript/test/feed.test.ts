// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { describe, it } from "node:test";

import { CursorExpired, MaturaAPI, MaturaAPIError, Sync, snapshotEvents } from "../src/index.js";
import { contractDb, stubServer, type Seen } from "./helpers.js";

const T = randomUUID();
const U = randomUUID();

function memberEvent(i: number, role: string, version: number) {
  return {
    id: `evt_${i}`, type: "matura.membership.updated",
    data: { object: "membership", version, membership: { tenant_id: T, user_id: U, tenant_role: role, status: "active" } },
  };
}

/** A stand-in for maturad's app endpoints: an index snapshot, a tenant snapshot and paged changes. */
async function fakeMaturad(pages: Record<string, unknown>, expireFirst = false) {
  let changeCalls = 0;
  return stubServer((req: Seen): [number, unknown] => {
    assert.equal(req.headers.authorization, "Basic " + Buffer.from("agentcanvas:s").toString("base64"));
    const url = new URL(req.url, "http://x");
    if (url.pathname === "/v1/apps/agentcanvas/snapshot") {
      if (url.searchParams.get("tenant")) {
        return [200, {
          cursor: "10",
          tenant: { id: T, slug: "acme", name: "Acme", kind: "company", status: "active", data_mode_default: "shared", version: 3 },
          users: [{ id: U, email: "ana@acme.test", status: "active", version: 2 }],
          memberships: [{ tenant_id: T, user_id: U, tenant_role: "owner", status: "active", version: 4 }],
          workspaces: [], grants: [], roles: [], placement: null, tenants: null,
        }];
      }
      return [200, { cursor: "10", tenants: [T], roles: [{ name: "admin", permissions: ["*"], version: 1 }], tenant: null,
        workspaces: [], users: [], memberships: [], grants: [], placement: null }];
    }
    assert.equal(url.pathname, "/v1/apps/agentcanvas/changes");
    assert.equal(url.searchParams.get("limit"), "500");
    const cursor = url.searchParams.get("cursor") ?? "0";
    changeCalls++;
    if (expireFirst && cursor === "10" && changeCalls === 1) {
      return [410, { type: "urn:matura:problem:cursor-expired", status: 410, detail: "too old" }];
    }
    return [200, pages[cursor] ?? { items: [], next_cursor: cursor, has_more: false }];
  });
}

function api(url: string) {
  return new MaturaAPI({ baseUrl: url + "/", clientId: "agentcanvas", clientSecret: "s" });
}

describe("Sync", () => {
  it("bootstraps from snapshots, then applies pages", async () => {
    const pages = {
      "10": { items: [memberEvent(11, "admin", 11)], next_cursor: "11", has_more: true },
      "11": { items: [memberEvent(12, "member", 12), memberEvent(11, "admin", 11)], next_cursor: "13", has_more: false },
    };
    const srv = await fakeMaturad(pages);
    try {
      const { db, contract } = await contractDb();
      const sync = new Sync({ api: api(srv.url), app: "agentcanvas", contract, transaction: db.transaction });
      assert.equal(await sync.catchUp(), 2);
      assert.deepEqual(db.all("SELECT tenant_role FROM matura_membership"), [{ tenant_role: "member" }]);
      assert.deepEqual(db.all("SELECT cursor FROM matura_sync_cursor"), [{ cursor: "13" }]);
      assert.deepEqual(db.all("SELECT name, permissions FROM matura_app_role"), [{ name: "admin", permissions: '["*"]' }]);
      assert.deepEqual(db.all("SELECT name, version FROM matura_tenant"), [{ name: "Acme", version: 3 }]);
      // nothing new: one call from the stored cursor
      const n = srv.seen.length;
      assert.equal(await sync.catchUp(), 0);
      assert.equal(srv.seen.length, n + 1);
      assert.ok(srv.seen.at(-1)!.url.endsWith("cursor=13"));
    } finally {
      await srv.close();
    }
  });

  it("takes a new snapshot when the cursor expired", async () => {
    const srv = await fakeMaturad({}, true);
    try {
      const { db, contract } = await contractDb();
      const sync = new Sync({ api: api(srv.url), app: "agentcanvas", contract, transaction: db.transaction });
      await sync.catchUp();
      const index = srv.seen.filter((s) => s.url.includes("/snapshot") && !s.url.includes("tenant="));
      assert.equal(index.length, 2);
    } finally {
      await srv.close();
    }
  });

  it("prunes the inbox, at most once an hour, and ignores its failure", async () => {
    const srv = await fakeMaturad({});
    try {
      const { db, contract } = await contractDb();
      const add = (id: string, days: number): void => void db.raw
        .prepare("INSERT INTO matura_inbox (event_id, received_at) VALUES (?, ?)")
        .run(id, new Date(Date.now() - days * 86_400_000).toISOString());
      const ids = () => db.all("SELECT event_id FROM matura_inbox ORDER BY event_id").map((r) => r["event_id"]);
      let now = Date.now();
      const sync = new Sync({ api: api(srv.url), app: "agentcanvas", contract, transaction: db.transaction, now: () => now });
      add("old", 8);
      add("fresh", 6);
      await sync.catchUp();
      assert.deepEqual(ids(), ["fresh"]);
      add("old", 8);
      now += 3_599_000;
      await sync.catchUp();
      assert.deepEqual(ids(), ["fresh", "old"]);
      now += 1_000;
      await sync.catchUp();
      assert.deepEqual(ids(), ["fresh"]);

      assert.equal(await contract.pruneInbox(db.executor), 0);
      add("old", 8);
      assert.equal(await contract.pruneInbox(db.executor), 1);
      contract.pruneInbox = async () => {
        throw new Error("no");
      };
      const warn = console.warn;
      console.warn = () => {};
      try {
        now += 3_600_000;
        assert.equal(await sync.catchUp(), 0);
      } finally {
        console.warn = warn;
      }
    } finally {
      await srv.close();
    }
  });

  it("turns snapshots into versioned events", () => {
    const evs = snapshotEvents({ cursor: "1", placement: { tenant_id: T, mode: "schema" }, grants: [{ id: "g", version: 5 }] });
    assert.deepEqual(evs.map((e) => [e.type, e.data?.version]), [["matura.grant.added", 5], ["matura.placement.updated", 0]]);
    assert.equal(evs[0]!.id, undefined);
  });
});

describe("MaturaAPI", () => {
  it("sends the app's own account of what it deleted with :deleted", async () => {
    const srv = await stubServer(() => [200, { state: "retiring" }]);
    try {
      const m = new MaturaAPI({ baseUrl: srv.url, clientId: "notes", clientSecret: "mts_x" });
      await m.placementDeleted("notes", "t1", { counts: { conversations: 12 } });
      await m.bindingDeleted("notes", "t1", "queue", { counts: { jobs: 3 } });
      await m.bindingDeleted("notes", "t1", "queue");
      assert.deepEqual(JSON.parse(srv.seen[0]!.body), { report: { counts: { conversations: 12 } } });
      assert.deepEqual(JSON.parse(srv.seen[1]!.body), { tenant: "t1", report: { counts: { jobs: 3 } } });
      assert.deepEqual(JSON.parse(srv.seen[2]!.body), { tenant: "t1" });
    } finally {
      await srv.close();
    }
  });

  it("calls the placement endpoints", async () => {
    const srv = await stubServer((req) => {
      if (req.url.endsWith("/credentials")) return [200, { user: "app_t_1", password: "pw", database: "app_t_acme" }];
      if (req.url.includes("missing")) return [404, { status: 404, detail: "not found" }];
      return [200, { state: "ready" }];
    });
    try {
      const m = new MaturaAPI({ baseUrl: srv.url, clientId: "notes", clientSecret: "mts_x" });
      assert.equal((await m.placement("notes", "t1"))["state"], "ready");
      await m.registerPlacement("notes", "t1", { locationLabel: "eu-1 / db", schemaName: "t_acme" });
      assert.equal((await m.credentials("notes", "t1", "migrate"))["user"], "app_t_1");
      await m.credentials("notes", "t1");
      await m.placementReady("notes", "t1");
      await m.placementDeleted("notes", "t1");
      assert.deepEqual(srv.seen.map((s) => [s.method, s.url]), [
        ["GET", "/v1/apps/notes/placements/t1"], ["PUT", "/v1/apps/notes/placements/t1"],
        ["POST", "/v1/apps/notes/placements/t1/credentials"], ["POST", "/v1/apps/notes/placements/t1/credentials"],
        ["POST", "/v1/apps/notes/placements/t1:ready"], ["POST", "/v1/apps/notes/placements/t1:deleted"],
      ]);
      assert.deepEqual(JSON.parse(srv.seen[1]!.body), { location_label: "eu-1 / db", schema_name: "t_acme" });
      assert.deepEqual(JSON.parse(srv.seen[2]!.body), { purpose: "migrate" });
      assert.deepEqual(JSON.parse(srv.seen[3]!.body), { purpose: "runtime" });
      assert.equal(srv.seen[4]!.body, "");
      assert.equal(srv.seen[0]!.headers.authorization, "Basic " + Buffer.from("notes:mts_x").toString("base64"));

      await assert.rejects(m.placement("notes", "missing"), (err: unknown) => {
        assert.ok(err instanceof MaturaAPIError);
        assert.equal(err.status, 404);
        assert.match(err.message, /not found/);
        return true;
      });
    } finally {
      await srv.close();
    }
  });

  it("reads changes and snapshots, and maps 410 to CursorExpired", async () => {
    const srv = await stubServer((req) => {
      if (req.url.includes("cursor=old")) return [410, { detail: "cursor is older than 30 days" }];
      if (req.url.includes("/snapshot")) return [200, { cursor: "5", tenants: [] }];
      return [200, { items: [], next_cursor: "9", has_more: false }];
    });
    try {
      const m = new MaturaAPI({ baseUrl: srv.url, clientId: "notes", clientSecret: "x" });
      assert.equal((await m.changes("notes")).next_cursor, "9");
      await m.changes("notes", "4", 50);
      await m.snapshot("notes");
      await m.snapshot("notes", T);
      await assert.rejects(m.changes("notes", "old"), (err: unknown) => err instanceof CursorExpired && /30 days/.test(err.message));
      assert.deepEqual(srv.seen.map((s) => s.url), [
        "/v1/apps/notes/changes?limit=500", "/v1/apps/notes/changes?limit=50&cursor=4", "/v1/apps/notes/snapshot",
        `/v1/apps/notes/snapshot?tenant=${T}`, "/v1/apps/notes/changes?limit=500&cursor=old",
      ]);
    } finally {
      await srv.close();
    }
  });
});

describe("Sync bootstrap", () => {
  const [T1, T2, T3, T4] = [1, 2, 3, 4].map((i) => `0192b7a4-6000-7000-8000-00000000000${i}`);
  const [U1, U2, U3] = [1, 2, 3].map((i) => `0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d1${i}`);
  const tenant = (id: string, status: string, version: number) =>
    ({ id, slug: `t-${id.slice(-1)}`, name: "T", kind: "company", status, data_mode_default: "shared", version });

  it("reads pages and repairs what a snapshot cannot carry", async () => {
    const { db, contract } = await contractDb();
    const hooks: string[] = [];
    for (const typ of ["matura.tenant_app.disabled", "matura.tenant.deleting", "matura.tenant.deleted"]) {
      contract.on(typ, (_db, e) => {
        hooks.push(`${String(e.type)} ${String(e["tenantid"])}`);
      });
    }
    const seed = [
      { id: "s1", type: "matura.app.role.created", data: { object: "app_role", version: 2, app_role: { name: "old", permissions: [] } } },
      { id: "s2", type: "matura.app.role.created", data: { object: "app_role", version: 3, app_role: { name: "editor", permissions: [] } } },
      ...[T1, T2, T3, T4].map((id, i) => ({ id: `t${i}`, type: "matura.tenant.created",
        data: { object: "tenant", version: 10, tenant: tenant(id!, "active", 10) } })),
      { id: "g1", type: "matura.grant.added", data: { object: "grant", version: 11, grant: { id: "0192b7a4-7000-7000-8000-0000000000a1",
        tenant_id: T1, subject_type: "user", subject_id: U1, role: "old", status: "active" } } },
    ];
    await db.transaction(async (x) => {
      for (const e of seed) await contract.apply(x, e);
    });
    const editor = { name: "editor", permissions: ["note.read"], version: 3 };
    const member = (u: string, version: number) => ({ tenant_id: T1, user_id: u, tenant_role: "member", status: "active", version });
    const user = (u: string, version: number) => ({ id: u, status: "active", version });
    const pages: Record<string, unknown> = {
      ":": { cursor: "7", as_of_version: 50, roles: [editor], tenants: [T1], next_page: "i2" },
      ":i2": { cursor: "8", as_of_version: 51, roles: [editor], tenants_left: [
        { tenant: tenant(T2!, "active", 10), app_status: "disabled", app_version: 40 },
        { tenant: tenant(T4!, "deleting", 45), app_status: "enabled", app_version: 9 }] },
      [`${T1}:`]: { cursor: "7", tenant: tenant(T1!, "active", 10), roles: [editor], memberships: [member(U1!, 20), member(U2!, 21)], next_page: "p2" },
      [`${T1}:p2`]: { cursor: "7", tenant: tenant(T1!, "active", 10), roles: [editor], memberships: [member(U3!, 22)], users: [user(U1!, 23)], next_page: "p3" },
      [`${T1}:p3`]: { cursor: "7", tenant: tenant(T1!, "active", 10), roles: [editor], users: [user(U2!, 24), user(U3!, 25)] },
    };
    const srv = await stubServer((req: Seen): [number, unknown] => {
      const url = new URL(req.url, "http://x");
      const page = pages[`${url.searchParams.get("tenant") ?? ""}:${url.searchParams.get("page") ?? ""}`];
      return page && url.searchParams.get("limit") === "2" ? [200, page] : [404, { detail: "not found" }];
    });
    try {
      const sync = new Sync({ api: new MaturaAPI({ baseUrl: srv.url, clientId: "notes", clientSecret: "s" }), app: "notes",
        contract, transaction: db.transaction, snapshotLimit: 2 });
      for (let i = 0; i < 2; i++) assert.equal(await sync.bootstrap(), "7"); // a second bootstrap repeats no hook
      assert.ok(srv.seen.some((s) => s.url.includes("page=p3")));
      assert.deepEqual(db.all("SELECT name, status FROM matura_app_role ORDER BY name"),
        [{ name: "editor", status: "active" }, { name: "old", status: "deleted" }]);
      assert.deepEqual(db.all("SELECT role, status FROM matura_role_grant"), [{ role: "old", status: "revoked" }]);
      assert.deepEqual(db.all("SELECT id, status FROM matura_tenant ORDER BY id"), [
        { id: T1, status: "active" }, { id: T2, status: "active" }, { id: T3, status: "deleted" }, { id: T4, status: "deleting" }]);
      assert.deepEqual(db.all("SELECT count(*) AS n FROM matura_membership"), [{ n: 3 }]);
      assert.deepEqual(db.all("SELECT count(*) AS n FROM matura_user WHERE version > 0"), [{ n: 3 }]);
      assert.deepEqual(hooks.sort(), [`matura.tenant.deleted ${T3}`, `matura.tenant.deleting ${T4}`,
        `matura.tenant_app.disabled ${T2}`]);
    } finally {
      await srv.close();
    }
  });
});

/** A change feed: a cursor is the number of events before it, and two events make a page. */
async function feedServer(events: unknown[]) {
  const feed = { events, floor: 0 }; // cursors below the floor have expired
  const srv = await stubServer((req) => {
    const url = new URL(req.url, "http://x");
    if (url.pathname.endsWith("/snapshot")) return [200, { cursor: String(feed.events.length), tenants: [], roles: [] }];
    const start = Number(url.searchParams.get("cursor"));
    if (start < feed.floor) return [410, { detail: "cursor expired" }];
    const end = Math.min(start + 2, feed.events.length);
    return [200, { items: feed.events.slice(start, end), next_cursor: String(end), has_more: end < feed.events.length }];
  });
  return { feed, srv };
}

const TENANT_1 = "0192b7a4-6000-7000-8000-000000000001";
const TENANT_2 = "0192b7a4-6000-7000-8000-000000000002";

const tenantEvent = (n: number, tid: string, name: string, changes = {}) => ({
  id: `evt_${n}`, type: "matura.tenant.updated", tenantid: tid,
  data: { object: "tenant", version: 100 + n, tenant: { id: tid, slug: "t" + tid.at(-1), name, status: "active", ...changes } },
});

describe("Sync.catchUpReport", () => {
  it("holds back a failing tenant only, in order, and skips an invalid event", async () => {
    const { feed, srv } = await feedServer([tenantEvent(1, TENANT_1, "one"), tenantEvent(2, TENANT_1, "bad"),
      tenantEvent(3, TENANT_2, "x", { slug: null }), tenantEvent(4, TENANT_2, "two"), tenantEvent(5, TENANT_1, "three")]);
    try {
      const { db, contract } = await contractDb();
      const sync = new Sync({ api: api(srv.url), app: "notes", contract, transaction: db.transaction });
      let broken = true;
      const seen: string[] = [];
      contract.on("tenant", (_db, e) => {
        const name = (e.data!["tenant"] as { name: string }).name;
        if (broken && name === "bad") throw new Error("the hook failed");
        seen.push(name);
      });
      await db.transaction((x) => contract.saveCursor(x, "0"));
      const state = () => [
        db.all("SELECT stream, cursor FROM matura_sync_cursor ORDER BY 1").map((r) => `${r["stream"]}=${r["cursor"]}`),
        db.all("SELECT name FROM matura_tenant ORDER BY id").map((r) => r["name"]),
      ];
      const waiting = [[`blocked:${TENANT_1}=0`, "changes=5"], ["one", "two"]];

      const first = await sync.catchUpReport();
      assert.equal(first.applied, 2);
      assert.deepEqual([Object.keys(first.skipped), first.blocked], [["evt_3"], { [TENANT_1]: "the hook failed" }]);
      assert.deepEqual(state(), waiting);
      const { error } = console;
      const logged: unknown[] = [];
      console.error = (m: unknown) => logged.push(m);
      try {
        assert.equal(await sync.catchUp(), 0); // it still fails, and nobody else waits
      } finally {
        console.error = error;
      }
      assert.equal(logged.length, 1);
      assert.deepEqual(state(), waiting);

      broken = false;
      feed.events.push(tenantEvent(6, TENANT_1, "four"));
      assert.deepEqual(await sync.catchUpReport(), { applied: 3, skipped: {}, blocked: {} });
      assert.deepEqual(state(), [["changes=6"], ["four", "two"]]);
      assert.deepEqual(seen, ["one", "two", "bad", "three", "four"]);

      // what a tenant waits for has left the feed: a snapshot takes its place
      await db.transaction((x) => contract.saveCursor(x, "0", `blocked:${TENANT_1}`));
      feed.floor = 5;
      assert.deepEqual((await sync.catchUpReport()).blocked, {});
      assert.deepEqual(state()[0], ["changes=6"]);
    } finally {
      await srv.close();
    }
  });

  it("stops at a failure that concerns every tenant", async () => {
    const { srv } = await feedServer([{ id: "evt_1", type: "matura.app.role.updated",
      data: { object: "app_role", version: 1, app_role: { name: "editor" } } }]);
    try {
      const { db, contract } = await contractDb();
      contract.on("app_role", () => { throw new Error("no"); });
      await db.transaction((x) => contract.saveCursor(x, "0"));
      const sync = new Sync({ api: api(srv.url), app: "notes", contract, transaction: db.transaction });
      await assert.rejects(sync.catchUp(), /^Error: no$/);
      assert.deepEqual(db.all("SELECT cursor FROM matura_sync_cursor"), [{ cursor: "0" }]);
    } finally {
      await srv.close();
    }
  });
});

describe("paths", () => {
  it("refuses . and .., which would make another call, and escapes the rest", async () => {
    const paths: string[] = [];
    const m = new MaturaAPI({ baseUrl: "http://maturad", clientId: "notes", clientSecret: "s",
      fetch: async (input) => {
        paths.push(new URL(String(input)).pathname);
        return Response.json({ items: [] });
      } });
    for (const v of [".", ".."]) {
      await assert.rejects(m.credentials("notes", v), RangeError);
      await assert.rejects(m.entitlements("notes", v), RangeError);
      await assert.rejects(m.binding("notes", "t1", v), RangeError);
      await assert.rejects(m.changes(v), RangeError);
    }
    assert.deepEqual(paths, []);
    await m.placement("notes", "../../admin/v1/users?x=#");
    await m.placement("notes", "a..b");
    assert.deepEqual(paths, ["/v1/apps/notes/placements/..%2F..%2Fadmin%2Fv1%2Fusers%3Fx%3D%23", "/v1/apps/notes/placements/a..b"]);
  });
});
