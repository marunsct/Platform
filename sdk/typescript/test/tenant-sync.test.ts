// SPDX-License-Identifier: Apache-2.0
// The contract tables in every tenant's storage (plan 24-contract), on a real PostgreSQL: each change reaches the
// storage of its tenant and no other, one storage that cannot be written neither blocks the rest nor loses its
// changes, and storage that is new or has moved gets a full copy.
import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { createServer, type AddressInfo, type Socket } from "node:net";
import { afterEach, beforeEach, describe, it } from "node:test";

import pg from "pg";

import {
  Contract, RoutingError, TenantSync, sign, webhookHandler, type MaturaEvent, type TenantSyncOptions,
} from "../src/index.js";
import { FakeMatura, adminUrl, type FakeTenant, type Mode } from "./fake-matura.js";

const MODES: Mode[] = ["shared", "schema", "database"];
type Row = Record<string, unknown>;

/** FakeMatura with a directory per tenant, the change feed and snapshots. */
class Directory extends FakeMatura {
  feed: MaturaEvent[] = [];
  pruned = 0;
  version = 0;
  readonly users = new Map<string, Row>();
  readonly directory = new Map<string, { workspaces: Row[]; memberships: Row[] }>();
  readonly credentialsOverride = new Map<string, Row>();
  readonly snapshotOverride = new Map<string, Row>();
  /** The placement call fails for this tenant. */
  noPlacement = "";

  next(): number {
    return ++this.version;
  }

  emit(type: string, object: string, payload: Row, tenant?: string): MaturaEvent {
    const n = this.feed.length + 1;
    payload["version"] ??= this.next();
    const e = {
      id: `evt_${this.app}_${n}`, sequence: String(n), type: `matura.${type}`, ...(tenant ? { tenantid: tenant } : {}),
      data: { object, version: payload["version"] as number, [object]: { ...payload } },
    };
    this.feed.push(e);
    return e;
  }

  private record(id: string): Row {
    return { id, slug: `s${id}`, name: `N ${id}`, status: "active", version: 1 };
  }

  async add(mode: Mode): Promise<FakeTenant> {
    const t = await this.tenant(mode);
    t.state = "provisioned";
    this.directory.set(t.id, { workspaces: [], memberships: [] });
    this.emit("tenant.created", "tenant", this.record(t.id), t.id);
    this.member(t.id);
    return t;
  }

  member(tenant: string, user?: string): string {
    if (!user) {
      user = randomUUID();
      const u = { id: user, email: `${user}@x.test`, status: "active", version: this.next() };
      this.users.set(user, u);
      this.emit("user.created", "user", u);
    }
    const m = { tenant_id: tenant, user_id: user, tenant_role: "member", status: "active", version: this.next() };
    this.directory.get(tenant)!.memberships.push(m);
    this.emit("membership.added", "membership", m, tenant);
    return user;
  }

  workspace(tenant: string, name: string): MaturaEvent {
    const w = { id: randomUUID(), tenant_id: tenant, name, status: "active", version: this.next() };
    this.directory.get(tenant)!.workspaces.push(w);
    return this.emit("workspace.created", "workspace", w, tenant);
  }

  rename(user: string, name: string): void {
    const u = { ...this.users.get(user)!, display_name: name, version: this.next() };
    this.users.set(user, u);
    this.emit("user.updated", "user", u);
  }

  appRole(name: string): MaturaEvent {
    return this.emit("app.role.created", "app_role", { name, permissions: ["x.read"] });
  }

  members(tenant: string): string[] {
    return this.directory.get(tenant)!.memberships.map((m) => String(m["user_id"]));
  }

  override async handle(url: URL, init: RequestInit): Promise<Response> {
    const answer = (status: number, body: unknown): Response => new Response(JSON.stringify(body), { status });
    const part = url.pathname.split("/")[4];
    if (part === "snapshot") {
      const id = url.searchParams.get("tenant");
      const cursor = String(this.feed.length);
      if (!id) return answer(200, { cursor, tenants: [...this.directory.keys()], roles: [] });
      const d = this.directory.get(id)!;
      return answer(200, {
        cursor, tenant: this.record(id), workspaces: d.workspaces, memberships: d.memberships,
        users: this.members(id).map((u) => this.users.get(u)), ...this.snapshotOverride.get(id),
      });
    }
    if (part === "changes") {
      const after = Number(url.searchParams.get("cursor") ?? 0);
      if (after < this.pruned) return answer(410, { detail: "cursor expired" });
      const end = Math.min(after + 3, this.feed.length); // small pages: a run takes several
      return answer(200, { items: this.feed.slice(after, end), next_cursor: String(end), has_more: end < this.feed.length });
    }
    if (this.noPlacement && url.pathname.endsWith(`/placements/${this.noPlacement}`)) return answer(503, {});
    const res = await super.handle(url, init);
    const override = this.credentialsOverride.get(url.pathname.split("/")[5]!);
    if (!override || !url.pathname.endsWith("/credentials") || !res.ok) return res;
    return answer(200, { ...((await res.json()) as Row), ...override });
  }

  /** `sql` on the tenant's storage, as the owner: the first column of each row, sorted and without repeats. */
  async column(t: FakeTenant, sql: string, values: unknown[] = []): Promise<string[]> {
    return this.asOwner(t, async (c) =>
      [...new Set((await c.query({ text: sql, values, rowMode: "array" })).rows.map((r: unknown[]) => String(r[0])))].sort());
  }

  async asOwner<T>(t: FakeTenant, fn: (c: pg.Client) => Promise<T>): Promise<T> {
    const c = new pg.Client({
      host: this.admin.hostname, port: Number(this.admin.port || 5432), database: t.database, user: t.owner,
      password: this.passwords.get(t.owner),
    });
    await c.connect();
    try {
      if (t.schema) await c.query(`SET search_path = ${t.schema}`);
      return await fn(c);
    } finally {
      await c.end();
    }
  }

  async migrate(t: FakeTenant): Promise<void> {
    await this.asOwner(t, (c) => new Contract("postgresql").create(c, { rls: t.mode === "shared" }));
    t.state = "ready";
  }

  names(t: FakeTenant): Promise<string[]> {
    return this.column(t, "SELECT name FROM matura_workspace");
  }
}

describe("TenantSync", { skip: adminUrl ? false : "MATURA_TEST_DATABASE_URL is not set" }, () => {
  let fake: Directory;
  const by = {} as Record<Mode, [FakeTenant, FakeTenant]>;
  let all: FakeTenant[] = [];

  beforeEach(async () => {
    fake = new Directory();
    for (const m of MODES) by[m] = [await fake.add(m), await fake.add(m)];
    all = MODES.flatMap((m) => by[m]);
    for (const t of all) await fake.migrate(t);
  });
  afterEach(() => fake.drop());

  const syncOf = (contract = new Contract("postgresql"), options: Partial<TenantSyncOptions> = {}): TenantSync =>
    new TenantSync({ api: fake.api, app: fake.app, contract, Client: pg.Client, onWarning: () => {}, ...options });

  /** Every storage holds its own tenants' rows, with their members' profiles, and nobody else's. */
  async function isolated(): Promise<void> {
    for (const group of [by.shared, ...[...by.schema, ...by.database].map((t) => [t])]) {
      const ids = group.map((t) => t.id).sort();
      const users = [...new Set(group.flatMap((t) => fake.members(t.id)))].sort();
      const t = group[0]!;
      assert.deepEqual(await fake.column(t, "SELECT id FROM matura_tenant"), ids, "CROSSED");
      assert.deepEqual(await fake.column(t, "SELECT tenant_id FROM matura_membership"), ids, "CROSSED");
      assert.deepEqual(await fake.column(t, "SELECT id FROM matura_user"), users, "CROSSED");
      for (const id of await fake.column(t, "SELECT tenant_id FROM matura_workspace")) assert.ok(ids.includes(id), "CROSSED");
    }
  }

  it("gives every tenant's storage its own rows and no others", async () => {
    const contract = new Contract("postgresql");
    let ran = 0;
    contract.on("membership", (_db, e) => {
      if (e.id) ran++;
    });
    const sync = syncOf(contract);
    const first = await sync.catchUp();
    assert.deepEqual([first.failed, first.waiting, first.copied], [{}, {}, all.map((t) => t.id).sort()]);
    await isolated();

    const known = fake.members(by.database[0].id)[0]!;
    fake.member(by.schema[0].id, known);
    fake.rename(known, "In two");
    for (const t of all) {
      fake.member(t.id);
      fake.workspace(t.id, `w ${t.id}`);
    }
    fake.appRole("editor");
    ran = 0;
    const second = await sync.catchUp();
    assert.deepEqual([second.failed, second.waiting, second.copied, ran], [{}, {}, [], 7]);
    await isolated();
    for (const t of all) {
      assert.ok((await fake.names(t)).includes(`w ${t.id}`));
      assert.deepEqual(await fake.column(t, "SELECT name FROM matura_app_role"), ["editor"]);
    }
    fake.member(by.database[1].id, known); // known before: arrives with the profile
    assert.deepEqual((await sync.catchUp()).failed, {});
    for (const t of [by.database[0], by.database[1], by.schema[0]]) {
      assert.deepEqual(await fake.column(t, "SELECT display_name FROM matura_user WHERE id = $1", [known]), ["In two"]);
    }
  });

  it("prunes every storage's inbox, at most once an hour", async () => {
    const sync = syncOf();
    await sync.catchUp();
    const homes = [by.shared[0], ...by.schema, ...by.database];
    const add = async (id: string, days: number): Promise<void> => {
      for (const t of homes) {
        await fake.asOwner(t, (c) => c.query(
          "INSERT INTO matura_inbox (event_id, received_at) VALUES ($1, now() - make_interval(days => $2))", [id, days]));
      }
    };
    await add("old", 8);
    await add("fresh", 6);
    (sync as unknown as { prunedAt: number | undefined }).prunedAt = undefined; // an hour has passed
    assert.deepEqual((await sync.catchUp()).failed, {});
    for (const t of homes) {
      const ids = await fake.column(t, "SELECT event_id FROM matura_inbox");
      assert.ok(ids.includes("fresh") && !ids.includes("old"), t.mode);
    }
    await add("older", 8);
    await sync.catchUp();
    assert.ok((await fake.column(homes[0]!, "SELECT event_id FROM matura_inbox")).includes("older"));
  });

  it("neither blocks the others nor loses events for a storage it cannot write", async () => {
    const [bad, good] = by.shared;
    let broken = true;
    const seen = new Set<string>();
    const contract = new Contract("postgresql");
    contract.on("matura.workspace.created", (_db, e) => {
      const w = (e.data as Row)["workspace"] as Row;
      if (broken && w["tenant_id"] === bad.id) throw new Error("the app's hook fails");
      seen.add(String(w["name"]));
    });
    await syncOf(contract).catchUp();
    const unreachable = by.database[0];
    const suspended = by.schema[0];
    fake.credentialsOverride.set(unreachable.id, { port: 1 });
    suspended.suspended = true;
    const unready = await fake.add("database");
    const sync = syncOf(contract, { retryAfterMs: 0 });
    for (const round of ["one", "two"]) {
      for (const t of [...all, unready]) fake.workspace(t.id, `${round} ${t.id}`);
      const r = await sync.catchUp();
      assert.ok(r.failed[unreachable.id] && r.failed[bad.id] && !r.failed[good.id], JSON.stringify(r));
      assert.match(r.waiting[suspended.id]!, /tenant-suspended/);
      assert.match(r.waiting[unready.id]!, /migrate/);
      for (const t of all) {
        const want = t !== unreachable && t !== suspended && t !== bad;
        assert.equal((await fake.names(t)).includes(`${round} ${t.id}`), want, `${round} ${t.mode} ${t.id}`);
      }
    }
    fake.credentialsOverride.clear();
    suspended.suspended = false;
    await fake.migrate(unready);
    broken = false;
    seen.clear();
    const r = await sync.catchUp();
    assert.deepEqual([r.failed, r.waiting, r.copied], [{}, {}, [unready.id]]);
    for (const t of [unreachable, suspended, bad, unready]) {
      for (const round of ["one", "two"]) {
        assert.ok((await fake.names(t)).includes(`${round} ${t.id}`), `lost ${round} of ${t.mode}`);
        // a storage written before is replayed from the feed, hooks included; the new one is copied
        if (t !== unready) assert.ok(seen.has(`${round} ${t.id}`), `the hook missed ${round} of ${t.mode}`);
      }
    }
  });

  it("misses nothing of a shared tenant it cannot locate for a while", async () => {
    const sync = syncOf();
    await sync.catchUp();
    const [lost, found] = by.shared;
    fake.noPlacement = lost.id;
    fake.workspace(lost.id, "meanwhile");
    fake.workspace(found.id, "other");
    const r = await sync.catchUp();
    assert.ok(r.failed[lost.id], JSON.stringify(r));
    assert.ok((await fake.names(found)).includes("other"));
    fake.noPlacement = "";
    assert.deepEqual((await sync.catchUp()).failed, {});
    assert.ok((await fake.names(lost)).includes("meanwhile"), "lost");
  });

  it("copies storage that moved, and storage behind what the feed keeps", async () => {
    const sync = syncOf();
    await sync.catchUp();
    const moved = by.database[0];
    const name = `${fake.app}_moved`;
    await fake.database(name, moved.user);
    moved.database = name;
    await fake.migrate(moved);
    assert.deepEqual((await sync.catchUp()).copied, [moved.id]);
    assert.deepEqual(await fake.column(moved, "SELECT user_id FROM matura_membership"), fake.members(moved.id));

    const behind = by.schema[1];
    fake.workspace(behind.id, "missed");
    (fake.feed.at(-1)!.data as Row)["workspace"] = {};
    fake.pruned = fake.feed.length;
    const r = await sync.catchUp();
    assert.ok(r.copied.includes(behind.id), JSON.stringify(r));
    assert.ok((await fake.names(behind)).includes("missed"));
  });

  it("never writes one tenant's rows into another's storage", async () => {
    await syncOf().catchUp();
    const [one, two] = by.database;
    const forged = fake.workspace(one.id, "forged");
    fake.feed.pop();
    await assert.rejects(syncOf().apply({ ...forged, tenantid: two.id } as MaturaEvent), RoutingError);
    // maturad answers one tenant's credentials call with another's storage
    fake.credentialsOverride.set(one.id, {
      database: two.database, user: two.user, password: fake.passwords.get(two.user),
    });
    fake.workspace(one.id, "crossed");
    let r = await syncOf().catchUp();
    assert.ok(r.failed[one.id]);
    assert.ok(!(await fake.names(two)).includes("crossed"), "CROSSED");
    fake.credentialsOverride.clear();
    fake.snapshotOverride.set(one.id, { memberships: fake.directory.get(two.id)!.memberships });
    r = await syncOf().refresh(one.id);
    assert.ok(r.failed[one.id] && !r.copied.length, JSON.stringify(r));
    fake.snapshotOverride.clear();
    await isolated();

    // storage the app manages: one URL for two tenants, together and one at a time
    one.manager = two.manager = "app";
    const url = new URL(fake.admin);
    url.username = one.owner;
    url.password = encodeURIComponent(fake.passwords.get(one.owner)!);
    url.pathname = "/" + one.database;
    url.search = "";
    const sync = syncOf(undefined, { appManaged: () => url.toString() });
    r = await sync.catchUp();
    assert.ok(r.failed[one.id] && r.failed[two.id], JSON.stringify(r));
    r = await sync.apply(fake.workspace(two.id, "wrong place"));
    assert.ok(r.failed[two.id], JSON.stringify(r));
    assert.ok(!(await fake.names(one)).includes("wrong place"), "CROSSED");
  });

  it("answers webhooks for a storage that does not answer, and catches it up later", async () => {
    await syncOf().catchUp();
    const [down, up] = by.database;
    const sockets: Socket[] = [];
    const silent = createServer((s) => sockets.push(s)); // accepts connections and never answers
    await new Promise<void>((resolve) => silent.listen(0, "127.0.0.1", resolve));
    fake.credentialsOverride.set(down.id, { host: "127.0.0.1", port: (silent.address() as AddressInfo).port });
    const receive = webhookHandler({
      secret: "whsec_t", tenants: syncOf(undefined, { webhookTimeoutMs: 2_000, retryAfterMs: 60_000 }),
    });
    const send = async (e: MaturaEvent): Promise<number> => {
      const body = JSON.stringify(e);
      return (await receive(body, { "matura-signature": sign("whsec_t", body) })).status;
    };
    try {
      for (const [i, limit] of [4_000, 1_000].entries()) {
        const started = Date.now();
        assert.equal(await send(fake.workspace(down.id, `late ${i}`)), 204);
        assert.ok(Date.now() - started < limit, `answered after ${Date.now() - started} ms`);
      }
      assert.equal(await send(fake.workspace(up.id, "now")), 204);
      assert.ok((await fake.names(up)).includes("now"));
      assert.equal(await send(fake.appRole("viewer")), 204);
      for (const t of all) {
        if (t !== down) assert.deepEqual(await fake.column(t, "SELECT name FROM matura_app_role"), ["viewer"]);
      }
      const wrong = { ...fake.workspace(up.id, "contradiction"), tenantid: down.id } as MaturaEvent;
      assert.equal(await send(wrong), 400);
    } finally {
      sockets.forEach((s) => s.destroy());
      silent.close();
    }
    fake.credentialsOverride.clear();
    const r = await syncOf().catchUp();
    assert.deepEqual([r.failed, r.waiting], [{}, {}]);
    for (const name of ["late 0", "late 1"]) assert.ok((await fake.names(down)).includes(name), `lost ${name}`);
    await isolated();
  });
});
