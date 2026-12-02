// SPDX-License-Identifier: Apache-2.0
// Which failed reads are tried again, and when. Mutations are never retried by themselves.
import { ApiError } from "./api";
import { RedirectingError } from "./auth";

/** A longer wait than this is shown to the user rather than sat through. */
const MAX_WAIT_S = 30;

export function shouldRetry(failures: number, err: unknown): boolean {
  if (err instanceof RedirectingError || failures >= 2) return false;
  if (!(err instanceof ApiError)) return true;
  if (err.status === 429) return (err.retryAfter ?? 0) <= MAX_WAIT_S;
  return err.status < 400 || err.status >= 500;
}

/** The server's Retry-After when it gave one, else exponential back-off. */
export function retryDelay(failures: number, err: unknown): number {
  if (err instanceof ApiError && err.retryAfter !== undefined) return Math.min(err.retryAfter, MAX_WAIT_S) * 1000;
  return Math.min(1000 * 2 ** failures, MAX_WAIT_S * 1000);
}
