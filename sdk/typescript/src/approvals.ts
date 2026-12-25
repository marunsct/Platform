// SPDX-License-Identifier: Apache-2.0
/**
 * A person's approval of what an agent wants to do (technical specification §20.6): the app asks
 * (`MaturaAPI.requestApproval`), the person answers in Matura's portal, and the app acts once (`MaturaAPI.approved`).
 *
 * Matura cannot stop an app that does not ask. The approval is on record only when the app asked for it.
 */

import { setTimeout as delay } from "node:timers/promises";

import { MaturaAPIError } from "./errors.js";

export interface ApprovalRequest {
  /** The app's own id: letters, digits and `. _ : -`, at most 200. */
  id: string;
  /** The id of the person who is asked. They hold the permission themselves. */
  person: string;
  /** The id of the agent, which holds the permission too. */
  agent: string;
  permission: string;
  /** What the agent wants to do, on one line of at most 200 characters. Shown as the app's words. */
  summary: string;
  /** Seconds for the answer and the use of it together: 60 to 86,400 (default 600). */
  expiresIn?: number;
}

export interface Approval {
  id: string;
  /** `expired` with `decided_at`: it was approved, and not used in time. */
  state: "pending" | "approved" | "refused" | "expired" | "used";
  person_id: string;
  agent_id: string;
  permission: string;
  summary: string;
  created_at: string;
  expires_at: string;
  decided_at: string | null;
  used_at: string | null;
  /** Where the person answers. */
  url: string;
}

export interface ApprovedOptions {
  /** How long to wait (default: until the request runs out). */
  timeoutMs?: number;
  /** Settles when the app got `matura.approval.decided` for this request: the answer is then looked up at once. */
  decided?: Promise<unknown>;
  /** How often to ask (default 2 s). */
  pollMs?: number;
}

type Source = {
  getApproval(app: string, tenantId: string, id: string): Promise<Approval>;
  useApproval(app: string, tenantId: string, id: string): Promise<Approval>;
};

/** Whether asking again may help: maturad is away or busy. */
function passing(err: unknown): boolean {
  if (err instanceof MaturaAPIError) return err.status >= 500 || [408, 425, 429].includes(err.status);
  return ["TypeError", "TimeoutError"].includes((err as { name?: string } | null)?.name ?? "");
}

export async function waitAndUse(api: Source, app: string, tenantId: string, id: string, o: ApprovedOptions): Promise<boolean> {
  const deadline = performance.now() + (o.timeoutMs ?? Infinity);
  // once it has settled it says nothing more, so later rounds wait their full time
  let woken = o.decided?.then(() => undefined, () => undefined);
  for (;;) {
    let state: Approval["state"] = "pending";
    let asked = 0;
    try {
      state = (await api.getApproval(app, tenantId, id)).state;
    } catch (err) {
      if (!passing(err)) throw err;
      asked = err instanceof MaturaAPIError ? (err.retryAfterSeconds ?? 0) * 1000 : 0;
    }
    if (state === "approved") {
      try {
        await api.useApproval(app, tenantId, id);
        return true;
      } catch (err) {
        if (err instanceof MaturaAPIError && err.status === 409 && err.problem === "approval-not-usable") return false;
        throw err;
      }
    }
    const left = deadline - performance.now();
    if (state !== "pending" || left <= 0) return false;
    const stop = new AbortController();
    const pause = delay(Math.min(Math.max(o.pollMs ?? 2_000, asked), left), "waited", { signal: stop.signal }).catch(() => "waited");
    if (!woken) await pause;
    else if ((await Promise.race([pause, woken])) !== "waited") {
      woken = undefined;
      stop.abort();
    }
  }
}
