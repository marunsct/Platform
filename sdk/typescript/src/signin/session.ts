// SPDX-License-Identifier: Apache-2.0
/** What a handler gets: who is signed in, and the token to call other services with. */

import type { Principal } from "../principal.js";

/** One of the person's organisations, for a chooser. */
export interface Organisation {
  id: string;
  slug: string;
  name: string;
  /** Whether the person can switch to it now; `reason` says why not. */
  selectable: boolean;
  reason: string | null;
  requires_mfa: boolean;
  current: boolean;
}

export class Session {
  readonly #token: string;
  readonly #organisations: (token: string, current: string | null) => Promise<Organisation[]>;

  /** The kit makes sessions; an app gets them. */
  constructor(
    readonly principal: Principal,
    accessToken: string,
    /** When the access token (or API key) ends. The kit refreshes it before that; the session itself lasts up to 12 hours. */
    readonly expiresAt: Date,
    organisations: (token: string, current: string | null) => Promise<Organisation[]>,
  ) {
    this.#token = accessToken;
    this.#organisations = organisations;
  }

  /** For calls to other services that accept this app's tokens. Do not send it to the browser. Empty when the request came with an API key. */
  get accessToken(): string {
    return this.#token;
  }

  /** The person's organisations; needs `maturaUrl`. Throws `SignInRefused` (503) when maturad does not answer. */
  organisations(): Promise<Organisation[]> {
    return this.#organisations(this.#token, this.principal.tenantId);
  }

  /** The person and the organisation only: a session that is logged or answered by mistake shows no token. */
  toJSON(): { user: string; organisation: string | null } {
    return { user: this.principal.userId, organisation: this.principal.tenantSlug ?? this.principal.tenantId };
  }

  toString(): string {
    const { user, organisation } = this.toJSON();
    return `Session(${user}, ${organisation})`;
  }

  [Symbol.for("nodejs.util.inspect.custom")](): string {
    return this.toString();
  }
}
