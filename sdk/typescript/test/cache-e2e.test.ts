// SPDX-License-Identifier: Apache-2.0
// TenantKeys against a real maturad, the users its Valkey driver made and real servers. It runs only under
// scripts/e2e-routing.sh, which makes the app and its tenants (scripts/e2e_sdk_cache.py).

import assert from "node:assert/strict";
import { Socket } from "node:net";
import { describe, it } from "node:test";

import pg from "pg";

import { KeySpace, MaturaAPI, TenantKeys, TenantNotReady, TenantSuspended } from "../src/index.js";

interface World {
  url: string;
  app: string;
  client_id: string;
  secret: string;
  shared: string[];
  tenant: string[];
  operator: Record<string, string>;
  control: string;
}

const raw = process.env["MATURA_CACHE_E2E"];
const wait = (ms: number): Promise<void> => new Promise((resolve) => setTimeout(resolve, ms));

/** The little of a Valkey client these checks need; the SDK works with any. */
class Valkey {
  private buffer = Buffer.alloc(0);
  private readonly answers: unknown[] = [];
  private waiting: (() => void) | undefined;
  closed = false;

  private constructor(private readonly socket: Socket) {
    socket.on("data", (chunk: Buffer) => {
      this.buffer = Buffer.concat([this.buffer, chunk]);
      for (let at = this.parse(0); at; at = this.parse(0)) {
        this.answers.push(at.value);
        this.buffer = this.buffer.subarray(at.end);
      }
      this.waiting?.();
    });
    const end = (): void => {
      this.closed = true;
      this.waiting?.();
    };
    socket.on("error", end).on("close", end);
  }

  static open(host: string, port: number): Promise<Valkey> {
    return new Promise((resolve, reject) => {
      const socket = new Socket();
      socket.once("error", reject);
      socket.connect(port, host, () => resolve(new Valkey(socket)));
    });
  }

  private parse(start: number): { value: unknown; end: number } | null {
    const eol = this.buffer.indexOf("\r\n", start);
    if (eol < 0) return null;
    const kind = String.fromCharCode(this.buffer[start]!);
    const rest = this.buffer.toString("utf8", start + 1, eol);
    let end = eol + 2;
    if (kind === "+") return { value: rest, end };
    if (kind === "-") return { value: new Error(rest), end };
    const n = Number(rest);
    if (kind === ":") return { value: n, end };
    if (n < 0) return { value: null, end };
    if (kind === "$") {
      return this.buffer.length < end + n + 2 ? null : { value: this.buffer.toString("utf8", end, end + n), end: end + n + 2 };
    }
    const items: unknown[] = [];
    for (let i = 0; i < n; i++) {
      const item = this.parse(end);
      if (!item) return null;
      items.push(item.value);
      end = item.end;
    }
    return { value: items, end };
  }

  /** The next answer or message, or undefined when none comes in time. */
  async next(ms = 5_000): Promise<unknown> {
    const until = Date.now() + ms;
    while (!this.answers.length && !this.closed && Date.now() < until) {
      await new Promise<void>((resolve) => {
        const timer = setTimeout(resolve, until - Date.now());
        this.waiting = () => {
          clearTimeout(timer);
          resolve();
        };
      });
    }
    return this.answers.shift();
  }

  async do(...args: string[]): Promise<unknown> {
    this.socket.write(`*${args.length}\r\n` + args.map((a) => `$${Buffer.byteLength(a)}\r\n${a}\r\n`).join(""));
    const answer = await this.next();
    if (answer instanceof Error) throw answer;
    if (answer === undefined) throw new Error("the connection is closed or silent");
    return answer;
  }

  close(): void {
    this.socket.destroy();
  }
}

describe("TenantKeys against a real maturad", { skip: raw ? false : "run scripts/e2e-routing.sh" }, () => {
  it("separates tenants' keys and channels, suspends, resumes and follows new passwords", { timeout: 240_000 }, async () => {
    const w = JSON.parse(raw!) as World;
    const api = new MaturaAPI({ baseUrl: w.url, clientId: w.client_id, clientSecret: w.secret });
    // credentials trusted for an hour: only a refused login or an invalidation makes the helper ask again
    const keys = new TenantKeys({ api, app: w.app, maxAgeMs: 3_600_000 });
    const opened: Valkey[] = [];
    const control = new pg.Client({ connectionString: w.control });
    /** Logs in as an app does: with the current login, asking again when the server refuses it. */
    const connect = async (tid: string): Promise<{ v: Valkey; s: KeySpace }> => {
      for (let attempt = 0; ; attempt++) {
        const s = await keys.forTenant(tid);
        const v = await Valkey.open(s.login.host, s.login.port);
        opened.push(v);
        try {
          await v.do("AUTH", s.login.username, s.login.password);
          return { v, s };
        } catch (err) {
          v.close();
          if (!(err as Error).message.startsWith("WRONGPASS") || attempt === 3) throw err;
          keys.expire(tid, s.login.password);
          await wait(200);
        }
      }
    };
    const refused = (v: Valkey, ...args: string[]): Promise<void> =>
      assert.rejects(v.do(...args), /^Error: NOPERM/, `CROSSED: ${args.join(" ")}`);
    const act = async (tenant: string, action: string): Promise<void> => {
      const res = await fetch(`${w.url}/admin/v1/tenants/${tenant}:${action}`, {
        method: "POST", headers: { ...w.operator, "content-type": "application/json" },
        body: JSON.stringify({ reason: "cache check" }),
      });
      assert.equal(res.status, 200, await res.text());
    };
    try {
      const tenants = [...w.shared, ...w.tenant];
      const own = new Map<string, { v: Valkey; s: KeySpace }>();
      for (const tid of tenants) {
        const c = await connect(tid);
        own.set(tid, c);
        await c.v.do("SET", c.s.key("greeting"), `of ${tid}`);
      }
      for (const [tid, { v, s }] of own) assert.equal(await v.do("GET", s.key("greeting")), `of ${tid}`, "CROSSED");
      for (const attacker of w.tenant) {
        const { v } = own.get(attacker)!;
        for (const victim of tenants.filter((t) => t !== attacker)) {
          const theirs = own.get(victim)!.s;
          await refused(v, "GET", theirs.key("greeting"));
          await refused(v, "SET", theirs.key("greeting"), "forged");
          await refused(v, "PUBLISH", theirs.channel("events"), "forged");
          await refused(v, "SUBSCRIBE", theirs.channel("events"));
          await refused(v, "PSUBSCRIBE", `${theirs.prefix}*`);
        }
      }
      for (const victim of w.tenant) await refused(own.get(w.shared[0]!)!.v, "GET", own.get(victim)!.s.key("greeting"));

      // publish and subscribe on the channel of the same name
      const listeners: [string, Valkey][] = [];
      for (const tid of tenants) {
        const l = await connect(tid);
        await l.v.do("SUBSCRIBE", l.s.channel("events"));
        listeners.push([tid, l.v]);
        if (l.s.login.mode === "tenant") {
          const p = await connect(tid);
          await p.v.do("PSUBSCRIBE", p.s.pattern());
          listeners.push([tid, p.v]);
        }
      }
      for (const [tid, { v, s }] of own) await v.do("PUBLISH", s.channel("events"), `from ${tid}`);
      for (const [tid, l] of listeners) {
        const heard = await l.next();
        assert.ok(Array.isArray(heard) && heard.at(-1) === `from ${tid}`, `${tid} heard ${JSON.stringify(heard)}`);
        assert.equal(await l.next(500), undefined, `CROSSED: ${tid} heard more`);
      }

      for (const tid of [w.shared[0]!, w.tenant[0]!]) {
        const held = own.get(tid)!;
        await act(tid, "suspend");
        keys.invalidate(tid);
        await assert.rejects(keys.forTenant(tid), TenantSuspended);
        if (held.s.login.mode === "tenant") {
          for (const until = Date.now() + 60_000; !held.v.closed; await wait(100)) {
            assert.ok(Date.now() < until, "a suspended tenant's connection stays open");
          }
        }
        await act(tid, "resume");
        keys.invalidate(tid);
        for (const until = Date.now() + 60_000; ; await wait(50)) {
          try {
            const back = await connect(tid);
            assert.equal(await back.v.do("GET", back.s.key("greeting")), `of ${tid}`);
            own.set(tid, back);
            break;
          } catch (err) {
            if (!(err instanceof TenantNotReady || err instanceof TenantSuspended) || Date.now() > until) throw err;
          }
        }
      }

      // passwords replaced in place: open connections go on, new ones log in after one refusal
      const old = new Map<string, string>();
      for (const tid of tenants) old.set(tid, (await keys.forTenant(tid)).login.password);
      await control.connect();
      const mine = "app_id = (SELECT id FROM app WHERE slug = $1) AND state <> 'deleted'";
      await control.query(`UPDATE binding SET password_changed_at = now() - interval '1000 days' WHERE ${mine}`, [w.app]);
      for (const until = Date.now() + 60_000; ; await wait(200)) {
        const left = await control.query(`SELECT count(*)::int AS n FROM binding WHERE ${mine} AND (pending_role_secret `
          + "IS NOT NULL OR password_changed_at < now() - interval '1 day')", [w.app]);
        if (left.rows[0]?.n === 0) break;
        assert.ok(Date.now() < until, "the passwords were not replaced");
      }
      for (const [tid, { v, s }] of own) {
        assert.equal(await v.do("GET", s.key("greeting")), `of ${tid}`);
        const fresh = await connect(tid);
        assert.notEqual(fresh.s.login.password, old.get(tid));
        assert.equal(await fresh.v.do("GET", fresh.s.key("greeting")), `of ${tid}`);
      }
    } finally {
      for (const v of opened) v.close();
      await control.end().catch(() => {});
    }
  });
});
