// SPDX-License-Identifier: Apache-2.0
/** Sessions kept on the server instead of in the cookie (contract §13.3). */

/**
 * Where the kit keeps sessions. `contents` is a sealed text of up to some tens of kilobytes: store it as it is. An error
 * of any method answers the request 503 and keeps the session.
 */
export interface SessionStore {
  /** The contents of a session, or null or undefined when there is none or its time is over. */
  get(id: string): Promise<string | null | undefined>;
  /** Write or replace a session. `sid` is its Keycloak session, for {@link deleteBySid}; `ttl` is in seconds. */
  set(id: string, sid: string, contents: string, ttl: number): Promise<unknown>;
  delete(id: string): Promise<unknown>;
  /** Delete every session of a Keycloak session (back-channel logout). */
  deleteBySid(sid: string): Promise<unknown>;
  /**
   * Wait for a short exclusive lock on a session, across every process, and return what releases it. It must end by
   * itself (30 seconds will do), so that a process that stops does not keep it.
   */
  lock(id: string): Promise<() => unknown>;
}

/** One lock per name in this process: waits for its turn and returns what releases it. */
export function locks(): (name: string) => Promise<() => void> {
  const last = new Map<string, Promise<void>>();
  return async (name) => {
    const before = last.get(name);
    let release!: () => void;
    const mine = new Promise<void>((r) => {
      release = r;
    });
    last.set(name, mine);
    await before;
    return () => {
      if (last.get(name) === mine) last.delete(name);
      release();
    };
  };
}

/** A store in this process's memory, for tests and for an app that runs as one process; a restart signs everybody out. */
export function memoryStore(opts: { now?: () => number } = {}): SessionStore {
  const now = opts.now ?? (() => Date.now() / 1000);
  const held = new Map<string, { sid: string; contents: string; until: number }>();
  let swept = now();
  return {
    async get(id) {
      const s = held.get(id);
      return s && s.until > now() ? s.contents : undefined;
    },
    async set(id, sid, contents, ttl) {
      if (now() - swept > 60) {
        swept = now();
        for (const [k, s] of held) if (s.until <= swept) held.delete(k);
      }
      held.set(id, { sid, contents, until: now() + ttl });
    },
    async delete(id) {
      held.delete(id);
    },
    async deleteBySid(sid) {
      for (const [k, s] of held) if (s.sid === sid) held.delete(k);
    },
    lock: locks(),
  };
}
