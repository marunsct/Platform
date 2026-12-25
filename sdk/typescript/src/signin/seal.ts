// SPDX-License-Identifier: Apache-2.0
/** Sealed values: AES-256-GCM under a key derived from the session secret (contract §13.3). */

import type { webcrypto } from "node:crypto";

import { b64url, hex, random, sha256, text, unb64url, utf8, type Bytes } from "../bytes.js";

export const SESSION_INFO = "matura-session-v1";
export const PENDING_INFO = "matura-signin-v1";

const NONCE = 12;
const TAG = 16;

export interface SealKey {
  readonly id: string;
  readonly key: webcrypto.CryptoKey;
}

/** The key for one use (`info`) of a session secret. */
export async function deriveKey(secret: Bytes, info: string): Promise<SealKey> {
  const base = await crypto.subtle.importKey("raw", secret, "HKDF", false, ["deriveBits"]);
  const params = { name: "HKDF", hash: "SHA-256", salt: new Uint8Array(0), info: utf8(info) };
  const raw = new Uint8Array(await crypto.subtle.deriveBits(params, base, 256));
  return {
    id: hex(await sha256(raw)).slice(0, 8),
    key: await crypto.subtle.importKey("raw", raw, "AES-GCM", false, ["encrypt", "decrypt"]),
  };
}

/** `associated` is what the value belongs to: it opens only there. Only the tests give the nonce. */
export async function seal(key: SealKey, associated: string, plain: string, nonce: Bytes = random(NONCE)): Promise<string> {
  const params = { name: "AES-GCM", iv: nonce, additionalData: utf8(associated) };
  const sealed = new Uint8Array(await crypto.subtle.encrypt(params, key.key, utf8(plain)));
  const out = new Uint8Array(NONCE + sealed.length);
  out.set(nonce);
  out.set(sealed, NONCE);
  return `v1.${key.id}.${b64url(out)}`;
}

/** How long the sealed value of `plain` is, without sealing it. */
export function sealedLength(plain: string): number {
  return "v1.00000000.".length + Math.ceil(((NONCE + utf8(plain).length + TAG) * 4) / 3);
}

/** The text of a sealed value and the key it was sealed with; undefined when it does not open, whatever the reason. */
export async function open(keys: readonly SealKey[], associated: string, value: string): Promise<{ text: string; key: SealKey } | undefined> {
  const [version, id, body, ...more] = value.split(".");
  if (version !== "v1" || body === undefined || more.length) return undefined;
  const raw = unb64url(body);
  if (!raw || raw.length < NONCE + TAG) return undefined;
  for (const key of keys) {
    if (key.id !== id) continue;
    const params = { name: "AES-GCM", iv: raw.subarray(0, NONCE), additionalData: utf8(associated) };
    try {
      return { text: text(new Uint8Array(await crypto.subtle.decrypt(params, key.key, raw.subarray(NONCE)))), key };
    } catch {
      // changed, or sealed for another place
    }
  }
  return undefined;
}
