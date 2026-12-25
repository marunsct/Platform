// SPDX-License-Identifier: Apache-2.0
// docs/contract/signin-vectors.json: what every sign-in kit does the same (contract §13).

import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { hex, sha256 } from "../src/bytes.js";
import { Verifier } from "../src/index.js";
import { clearedNames, cookieNames, joinSession, readable, splitSession } from "../src/signin/cookies.js";
import { errorPageHeaders, errorPageHtml } from "../src/signin/page.js";
import {
  ERRORS, addPending, authorizationParameters, backendAddress, browserAddress, callbackError, isNavigation, isPage,
  organisationOk, returnToOk, sameSite, takePending, tokenError, type Pending,
} from "../src/signin/rules.js";
import { deriveKey, open, seal } from "../src/signin/seal.js";
import { readAppUrl, readSecrets } from "../src/signin/settings.js";
import { repoFile } from "./helpers.js";

// eslint-disable-next-line @typescript-eslint/no-explicit-any
const V: any = JSON.parse(repoFile("docs/contract/signin-vectors.json"));
const INFO = { session: "matura-session-v1", signin: "matura-signin-v1" } as const;
const unhex = (s: string) => new Uint8Array(Buffer.from(s, "hex"));

describe("sign-in vectors", () => {
  it("keys", async () => {
    for (const k of V.keys) {
      const [secret] = readSecrets(k.secret);
      assert.equal(hex(secret!), k.secret_hex);
      for (const use of ["session", "signin"] as const) {
        assert.equal(k[use].info, INFO[use]);
        const key = await deriveKey(secret!, INFO[use]);
        assert.equal(key.id, k[use].key_id, k.name);
      }
    }
  });

  it("secrets_setting", () => {
    for (const s of V.secrets_setting) {
      if (s.secrets === null) assert.throws(() => readSecrets(s.value), /session_secret|sessionSecret/, s.name);
      else assert.equal(readSecrets(s.value).length, s.secrets, s.name);
    }
  });

  it("sealing", async () => {
    for (const s of V.sealing) {
      const key = await deriveKey(readSecrets(s.secret)[0]!, INFO[s.use as "session"]);
      assert.equal(await seal(key, s.associated_data, s.plaintext, unhex(s.nonce_hex)), s.value, s.name);
      assert.equal((await open([key], s.associated_data, s.value))?.text, s.plaintext, s.name);
      assert.notEqual(await seal(key, s.associated_data, s.plaintext), s.value, "a nonce is used once");
    }
  });

  it("opening", async () => {
    for (const o of V.opening) {
      const keys = await Promise.all(o.secrets.map((s: string) => deriveKey(readSecrets(s)[0]!, INFO[o.use as "session"])));
      const got = await open(keys, o.associated_data, o.value);
      assert.equal(got?.text ?? null, o.plaintext, o.name);
      assert.equal(got !== undefined, o.opens, o.name);
      if (got) assert.equal(got.key !== keys[0], o.reseal, o.name);
    }
  });

  it("splitting", () => {
    const { name, alphabet, split, join, cap } = V.splitting;
    const names = { session: name };
    const all = [name, `${name}.0`, `${name}.1`, `${name}.2`];
    for (const s of split) {
      const value = alphabet.repeat(Math.ceil(s.length / alphabet.length)).slice(0, s.length);
      const parts = splitSession(name as string, value);
      if (s.error) {
        assert.equal(parts, undefined);
        continue;
      }
      assert.deepEqual(Object.fromEntries([...parts!].map(([k, v]) => [k, v.length])), s.set);
      assert.deepEqual(clearedNames(names, new Map(all.map((n) => [n, "x"])), parts!).sort(), [...s.clear].sort());
      assert.equal(joinSession(name, parts!), value);
    }
    for (const j of join) assert.equal(joinSession(name, new Map(Object.entries<string>(j.cookies))) ?? null, j.value, j.name);
    for (const c of cap) {
      const cookies = new Map(Object.entries(c.lengths).map(([k, n]) => [k, "a".repeat(n as number)]));
      assert.equal(readable(names, cookies), c.read, JSON.stringify(c));
    }
  });

  it("return_to, organisation", () => {
    for (const r of V.return_to) assert.equal(returnToOk(r.value), r.accepted, JSON.stringify(r.value.slice(0, 80)));
    for (const o of V.organisation) assert.equal(organisationOk(o.value), o.accepted, JSON.stringify(o.value));
  });

  it("app_url", () => {
    for (const a of V.app_url) {
      if (a.origin === null) {
        assert.throws(() => readAppUrl(a.value), /appUrl/, a.value);
        continue;
      }
      assert.equal(readAppUrl(a.value), a.origin);
      const { secure, ...names } = cookieNames(a.origin);
      assert.deepEqual({ secure, cookies: names }, { secure: a.secure, cookies: a.cookies });
    }
  });

  it("endpoints", () => {
    for (const e of V.endpoints) {
      for (const c of e.cases) {
        const f = c.use === "backend" ? backendAddress : browserAddress;
        assert.equal(f(c.found, e.issuer, e.internal_issuer ?? ""), c.address, c.found);
      }
    }
  });

  it("authorization", async () => {
    for (const a of V.authorization) {
      const pending: Pending = { s: a.state, c: a.verifier, r: "/", o: a.organisation, u: a.step_up, n: 0, t: 0 };
      const got = await authorizationParameters(a.client_id, `${a.app_url}${a.prefix}/callback`, pending);
      assert.deepEqual(Object.fromEntries(got), a.parameters, a.name);
    }
  });

  it("pending_signins", () => {
    const list = (json: string | null): Pending[] => (json ? JSON.parse(json).p : []);
    const written = (p: Pending[]) => (p.length ? JSON.stringify({ v: 1, p }) : null);
    for (const a of V.pending_signins.add) assert.equal(written(addPending(list(a.before), a.new, a.now)), a.after, a.name);
    for (const t of V.pending_signins.take) {
      const { found, rest } = takePending(list(t.before), t.state, t.now);
      assert.deepEqual(found ?? null, t.found, t.name);
      assert.equal(written(rest), t.after, t.name);
    }
  });

  it("cross_site, navigation", () => {
    for (const c of V.cross_site) assert.equal(sameSite(new Headers(c.headers), c.app_url), c.accepted, JSON.stringify(c.headers));
    for (const n of V.navigation) {
      assert.equal(isNavigation(n.method, new Headers(n.headers)), n.navigation, JSON.stringify(n));
      assert.equal(isPage(n.method, new Headers(n.headers), true), n.page, JSON.stringify(n));
    }
  });

  it("errors, callback_errors, token_errors", () => {
    assert.deepEqual(Object.entries(ERRORS).map(([code, [status, text]]) => ({ code, status, text })), V.errors);
    for (const c of V.callback_errors) {
      assert.equal(callbackError(c.error, c.error_description, false), c.first, JSON.stringify(c));
      assert.equal(callbackError(c.error, c.error_description, true), c.second, JSON.stringify(c));
    }
    for (const t of V.token_errors) {
      assert.equal(tokenError(t.status, t.body, "first"), t.code_first, JSON.stringify(t));
      assert.equal(tokenError(t.status, t.body, "second"), t.code_second, JSON.stringify(t));
      assert.equal(tokenError(t.status, t.body, "refresh"), t.refresh, JSON.stringify(t));
    }
  });

  it("error_page", async () => {
    assert.deepEqual(await errorPageHeaders(), V.error_page.headers);
    assert.deepEqual(new Set(V.error_page.cases.map((c: { code: string }) => c.code)), new Set(Object.keys(ERRORS)));
    for (const c of V.error_page.cases) assert.equal(errorPageHtml(c.code, c.prefix, c.portal_url), c.html);
  });

  it("store", async () => {
    assert.equal(hex(await sha256(V.store.half)), V.store.h);
    assert.equal(`v1.s.${V.store.id}.${V.store.half}`, V.store.cookie);
  });

  it("logout_tokens", async () => {
    const { issuer, client_id: audience, now, jwks, cases } = V.logout_tokens;
    const verifier = new Verifier({ issuer, audience, jwks, now: () => now });
    for (const c of cases) {
      if (c.valid) assert.equal(await verifier.verifyLogoutToken(c.token), c.sid, c.name);
      else await assert.rejects(verifier.verifyLogoutToken(c.token), { name: "InvalidToken" }, c.name);
    }
  });
});
