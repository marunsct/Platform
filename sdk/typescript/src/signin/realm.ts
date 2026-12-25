// SPDX-License-Identifier: Apache-2.0
/** Calls to the realm: discovery, tokens, sign-out (contract §13.1). */

import { Verifier } from "../tokens.js";
import { backendAddress, browserAddress, oauthError } from "./rules.js";
import type { Settings } from "./settings.js";

const TIMEOUT_MS = 10_000;

/** The realm, maturad or the session store did not answer: 503, the session stays. */
export class Unavailable extends Error {}

type Endpoint = "authorization_endpoint" | "token_endpoint" | "jwks_uri" | "end_session_endpoint" | "revocation_endpoint";
type Discovery = Record<string, unknown>;

export class Realm {
  private found: { doc: Discovery; verifier: Verifier } | undefined;
  private reading: Promise<{ doc: Discovery; verifier: Verifier }> | undefined;

  constructor(private readonly s: Settings) {}

  log(message: string): void {
    (this.s.log ?? console.warn)(`matura sign-in: ${message}`);
  }

  fetch(url: string, init: RequestInit = {}): Promise<Response> {
    // a redirect is not followed: the client's secret goes to the address in the settings and nowhere else
    return (this.s.fetch ?? globalThis.fetch)(url, { ...init, redirect: "manual", signal: AbortSignal.timeout(TIMEOUT_MS) });
  }

  private async read(): Promise<{ doc: Discovery; verifier: Verifier }> {
    const { issuer, internalIssuer, clientId: audience, now, fetch, revocations, rolePermissions } = this.s;
    const url = `${internalIssuer || issuer}/.well-known/openid-configuration`;
    try {
      const r = await this.fetch(url, { headers: { accept: "application/json" } });
      if (!r.ok) throw new Error(`HTTP ${r.status}`);
      const doc = (await r.json()) as Discovery;
      if (doc?.["issuer"] !== issuer) throw new Error(`its issuer is ${String(doc?.["issuer"])}, not ${issuer}`);
      for (const name of ["authorization_endpoint", "token_endpoint", "jwks_uri"]) {
        if (typeof doc[name] !== "string") throw new Error(`it has no ${name}`);
      }
      const jwksUrl = backendAddress(doc["jwks_uri"] as string, issuer, internalIssuer);
      return { doc, verifier: new Verifier({ issuer, audience, jwksUrl, now, fetch, revocations, rolePermissions }) };
    } catch (err) {
      throw new Unavailable(`cannot read ${url}: ${(err as Error).message}`);
    }
  }

  /** Discovery, read at first use and kept once it has succeeded. */
  private async discovery(): Promise<{ doc: Discovery; verifier: Verifier }> {
    return (this.found ??= await (this.reading ??= this.read().finally(() => {
      this.reading = undefined;
    })));
  }

  async verifier(): Promise<Verifier> {
    return (await this.discovery()).verifier;
  }

  /** Whether the realm says that it names itself in every authorisation answer (RFC 9207). */
  async namesItself(): Promise<boolean> {
    return (await this.discovery()).doc["authorization_response_iss_parameter_supported"] === true;
  }

  private async endpoint(name: Endpoint): Promise<string> {
    const at = (await this.discovery()).doc[name];
    if (typeof at !== "string") throw new Unavailable(`the realm has no ${name}`);
    return at;
  }

  async forBrowser(name: Endpoint): Promise<string> {
    return browserAddress(await this.endpoint(name), this.s.issuer, this.s.internalIssuer);
  }

  /** Post a form with the client's fields; `status` null when there was no answer. */
  async post(name: Endpoint, fields: Record<string, string>): Promise<{ status: number | null; body: string | null }> {
    const { issuer, internalIssuer, clientId, clientSecret } = this.s;
    try {
      const url = backendAddress(await this.endpoint(name), issuer, internalIssuer);
      const body = new URLSearchParams({ ...fields, client_id: clientId, ...(clientSecret ? { client_secret: clientSecret } : {}) });
      const r = await this.fetch(url, {
        method: "POST", body: body.toString(),
        headers: { accept: "application/json", "content-type": "application/x-www-form-urlencoded" },
      });
      const text = await r.text();
      // the code of the error only: the rest may hold what was sent
      if (!r.ok) this.log(`${name} answered ${r.status} ${oauthError(text).error.replace(/[^a-z_]/g, "").slice(0, 40)}`.trim());
      return { status: r.status, body: text };
    } catch (err) {
      this.log(`no answer from the ${name}: ${(err as Error).message}`);
      return { status: null, body: null };
    }
  }
}
