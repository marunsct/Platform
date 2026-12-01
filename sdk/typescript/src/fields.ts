// SPDX-License-Identifier: Apache-2.0
/**
 * Field encryption under tenant keys (technical specification §9.2). A {@link FieldCipher} gets a data key per tenant
 * from maturad, encrypts fields with it locally (AES-256-GCM), and stores the data key sealed under the tenant key
 * inside each value, so it can be opened again later, and never again once the tenant is deleted (crypto-shredding).
 * Every Matura SDK reads and writes the same values:
 *
 * `mfe1:<base64url wrapped data key>:<base64url nonce || ciphertext and tag>`
 *
 * (both without padding; the additional data is `tenant:<tenant>|<aad>`).
 */

import { createCipheriv, createDecipheriv, randomBytes } from "node:crypto";

import { MaturaAPIError } from "./errors.js";

/** The value is not an encrypted field, was changed, or belongs to another tenant or place. */
export class FieldError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "FieldError";
  }
}

/** The tenant was deleted and its keys destroyed: the value cannot be decrypted, ever. */
export class TenantKeyDestroyed extends Error {
  readonly status = 410;
  constructor(options?: { cause?: unknown }) {
    super("the tenant's keys were destroyed", options);
    this.name = "TenantKeyDestroyed";
  }
}

/** The tenant's own key-encryption key (BYOK) refused or was not reachable; try again later. */
export class TenantKeyUnavailable extends Error {
  readonly status = 503;
  constructor(options?: { cause?: unknown }) {
    super("the tenant's own key is not available", options);
    this.name = "TenantKeyUnavailable";
  }
}

/** A data key as maturad gives it: in the clear, and sealed under the tenant key. */
export interface DataKey {
  plaintext: Uint8Array;
  wrapped: Uint8Array;
  keyVersion: number;
}

/** What the cipher needs of {@link MaturaAPI}. */
export interface DataKeySource {
  newDataKey(app: string, tenantId: string): Promise<DataKey>;
  unwrapDataKey(app: string, tenantId: string, wrapped: Uint8Array): Promise<Uint8Array>;
}

export interface FieldCipherOptions {
  /** A {@link MaturaAPI}. */
  api: DataKeySource;
  /** The app's slug. */
  app: string;
  /** How long one data key encrypts a tenant's new values (default 1 hour). */
  maxAgeMs?: number;
  /** Data keys kept for decrypting, and tenants with a key for new values (default 10,000 each). */
  maxKeys?: number;
  /** Milliseconds since the epoch, for tests. */
  now?: () => number;
}

const PREFIX = "mfe1:";
/** A key that opened values is used this long before maturad is asked again, so that a destroyed key stops working. */
const UNWRAPPED_FOR_MS = 5 * 60_000;
const NONCE = 12;
const TAG = 16;
const B64URL = /^[A-Za-z0-9_-]+$/;

interface Held {
  key: Buffer;
  at: number;
  wrapped: string;
}

interface Opened {
  tenant: string;
  key: Buffer;
  at: number;
}

function decode(s: string): Buffer {
  if (!B64URL.test(s) || s.length % 4 === 1) throw new FieldError("not an encrypted field");
  return Buffer.from(s, "base64url");
}

function bytes(v: string | Uint8Array): Uint8Array {
  return typeof v === "string" ? Buffer.from(v, "utf8") : v;
}

function additional(tenant: string, aad: string | Uint8Array): Buffer {
  return Buffer.concat([Buffer.from(`tenant:${tenant}|`, "utf8"), bytes(aad)]);
}

function keyError(err: unknown): unknown {
  if (err instanceof MaturaAPIError) {
    if (err.status === 410) return new TenantKeyDestroyed({ cause: err });
    if (err.status === 503) return new TenantKeyUnavailable({ cause: err });
  }
  return err;
}

/**
 * Encrypts and decrypts fields of one app for any tenant; make one per process. `tenantId` is the tenant's id as the
 * token carries it; `aad` binds a value to its place (say the table, column and row id), and {@link decrypt} must be
 * given the same.
 *
 * Plaintext data keys are kept in memory only: a tenant's key for new values for an hour (`maxAgeMs`), keys that opened
 * values for 5 minutes, at most `maxKeys` of each. A key that leaves the cache is overwritten.
 *
 * ```ts
 * const cipher = new FieldCipher({ api, app: "notes" });
 * const sealed = await cipher.encrypt(tenantId, email, `users.email:${userId}`);
 * const email = (await cipher.decrypt(tenantId, sealed, `users.email:${userId}`)).toString();
 * ```
 */
export class FieldCipher {
  private readonly current = new Map<string, Held>(); // tenant -> key for new values, oldest first
  private readonly minting = new Map<string, Promise<Held>>();
  private readonly opened = new Map<string, Opened>(); // tenant and sealed key; the one used last at the end
  private readonly byAge = new Set<string>(); // unwrapped longest ago first
  private readonly maxAge: number;
  private readonly max: number;
  private readonly now: () => number;
  private forgets = 0; // so that an answer older than a forget is not kept

  constructor(private readonly o: FieldCipherOptions) {
    this.maxAge = o.maxAgeMs && o.maxAgeMs > 0 ? o.maxAgeMs : 3_600_000;
    this.max = o.maxKeys && o.maxKeys > 0 ? o.maxKeys : 10_000;
    this.now = o.now ?? Date.now;
  }

  /** A text value (`mfe1:…`) to store instead of `plaintext`. */
  async encrypt(tenantId: string, plaintext: string | Uint8Array, aad: string | Uint8Array = ""): Promise<string> {
    let held = this.current.get(tenantId);
    if (!held || this.now() - held.at >= this.maxAge) held = await this.mint(tenantId);
    // used before anything else can run, so nothing has overwritten it
    const nonce = randomBytes(NONCE);
    const cipher = createCipheriv("aes-256-gcm", held.key, nonce, { authTagLength: TAG });
    cipher.setAAD(additional(tenantId, aad));
    const sealed = Buffer.concat([nonce, cipher.update(bytes(plaintext)), cipher.final(), cipher.getAuthTag()]);
    return `${PREFIX}${held.wrapped}:${sealed.toString("base64url")}`;
  }

  /**
   * Open a value {@link encrypt} made for the same tenant and `aad`. Rejects with {@link FieldError},
   * {@link TenantKeyDestroyed} or {@link TenantKeyUnavailable}.
   */
  async decrypt(tenantId: string, value: string, aad: string | Uint8Array = ""): Promise<Buffer> {
    const colon = value.indexOf(":", PREFIX.length);
    if (!value.startsWith(PREFIX) || colon < 0) throw new FieldError("not an encrypted field");
    const wrapped = value.slice(PREFIX.length, colon);
    const raw = decode(wrapped);
    const sealed = decode(value.slice(colon + 1));
    if (sealed.length < NONCE + TAG) throw new FieldError("not an encrypted field");
    const key = await this.unwrap(tenantId, wrapped, raw);
    try {
      const decipher = createDecipheriv("aes-256-gcm", key, sealed.subarray(0, NONCE), { authTagLength: TAG });
      decipher.setAAD(additional(tenantId, aad));
      decipher.setAuthTag(sealed.subarray(sealed.length - TAG));
      return Buffer.concat([decipher.update(sealed.subarray(NONCE, sealed.length - TAG)), decipher.final()]);
    } catch {
      throw new FieldError("the field was changed, or belongs to another tenant or place");
    } finally {
      key.fill(0);
    }
  }

  /** Drop and overwrite the cached keys of a tenant (on `matura.tenant.deleted`). Other tenants' keys stay. */
  forget(tenantId: string): void {
    this.forgets++;
    this.minting.delete(tenantId);
    this.dropCurrent(tenantId);
    for (const [id, o] of this.opened) if (o.tenant === tenantId) this.drop(id);
  }

  /**
   * A new data key for the tenant's new values, asked for once however many callers ask at the same time. The key that
   * comes back belongs to the cache, or to this request alone when the tenant was forgotten meanwhile.
   */
  private async mint(tenantId: string): Promise<Held> {
    let pending = this.minting.get(tenantId);
    if (!pending) {
      const ask = async (self: () => Promise<Held>): Promise<Held> => {
        await Promise.resolve(); // so that the request is on record before it can end
        let answer: DataKey;
        try {
          answer = await this.o.api.newDataKey(this.o.app, tenantId);
        } catch (err) {
          if (this.minting.get(tenantId) === self()) this.minting.delete(tenantId);
          throw keyError(err);
        }
        const held = { key: Buffer.from(answer.plaintext), at: this.now(),
          wrapped: Buffer.from(answer.wrapped).toString("base64url") };
        if (this.minting.get(tenantId) !== self()) return held; // forgotten meanwhile: keep nothing
        this.minting.delete(tenantId);
        // a copy for each caller that waits: the cache's may be overwritten before they run
        this.keep(tenantId, { ...held, key: Buffer.from(held.key) });
        return held;
      };
      const request: Promise<Held> = ask(() => request);
      this.minting.set(tenantId, (pending = request));
    }
    return pending;
  }

  private keep(tenantId: string, held: Held): void {
    for (const [t, old] of this.current) {
      if (t === tenantId || this.now() - old.at >= this.maxAge) this.dropCurrent(t);
    }
    while (this.current.size >= this.max) this.dropCurrent(this.current.keys().next().value!);
    this.current.set(tenantId, held);
    this.remember(idOf(tenantId, held.wrapped), tenantId, Buffer.from(held.key));
  }

  private dropCurrent(tenantId: string): void {
    this.current.get(tenantId)?.key.fill(0);
    this.current.delete(tenantId);
  }

  /** Keep an opened data key, which the cache then owns. */
  private remember(id: string, tenant: string, key: Buffer): void {
    const now = this.now();
    for (const oldest of this.byAge) {
      if (now - this.opened.get(oldest)!.at < UNWRAPPED_FOR_MS) break;
      this.drop(oldest);
    }
    this.drop(id);
    while (this.opened.size >= this.max) this.drop(this.opened.keys().next().value!);
    this.opened.set(id, { tenant, key, at: now });
    this.byAge.add(id);
  }

  private drop(id: string): void {
    this.opened.get(id)?.key.fill(0);
    this.opened.delete(id);
    this.byAge.delete(id);
  }

  /** The data key sealed in `wrapped`: a copy, for the caller to overwrite. */
  private async unwrap(tenantId: string, wrapped: string, raw: Buffer): Promise<Buffer> {
    const id = idOf(tenantId, wrapped);
    const held = this.opened.get(id);
    if (held && this.now() - held.at < UNWRAPPED_FOR_MS) {
      this.opened.delete(id);
      this.opened.set(id, held);
      return Buffer.from(held.key);
    }
    const forgets = this.forgets;
    let plain: Uint8Array;
    try {
      plain = await this.o.api.unwrapDataKey(this.o.app, tenantId, raw);
    } catch (err) {
      throw keyError(err);
    }
    if (this.forgets === forgets) this.remember(id, tenantId, Buffer.from(plain));
    return Buffer.from(plain);
  }
}

// the tenant is part of the name: a key is only ever used for the tenant maturad gave it for
function idOf(tenantId: string, wrapped: string): string {
  return JSON.stringify([tenantId, wrapped]);
}
