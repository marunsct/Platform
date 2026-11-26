// SPDX-License-Identifier: Apache-2.0
import { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, createApiClient, parseRetryAfter } from "./api";
import { errorText } from "./errors";
import { retryDelay, shouldRetry } from "./retry";

const limited = (retryAfter?: number) => new ApiError(429, "https://matura.dev/problems/rate-limited", "slow down", retryAfter);

afterEach(() => vi.useRealTimers());

describe("rate limiting", () => {
  it("reads Retry-After as seconds or a date", () => {
    expect(parseRetryAfter("7")).toBe(7);
    expect(parseRetryAfter("Thu, 26 Nov 2026 10:00:30 GMT", Date.parse("2026-11-26T10:00:00Z"))).toBe(30);
    expect(parseRetryAfter("Thu, 26 Nov 2026 09:00:00 GMT", Date.parse("2026-11-26T10:00:00Z"))).toBe(0);
    expect(parseRetryAfter(null)).toBeUndefined();
    expect(parseRetryAfter("soon")).toBeUndefined();
  });

  it("carries it on the error and says how long to wait", async () => {
    const api = createApiClient({
      auth: { headers: async () => ({}), reauthenticate: () => true },
      fetch: (async () => new Response("{}", { status: 429, headers: { "Retry-After": "12" } })) as typeof fetch,
    });
    const err = (await api.get("/v1/me").catch((e: unknown) => e)) as ApiError;
    expect(err.retryAfter).toBe(12);
    expect(errorText(err)).toBe("Too many requests. Try again in 12 seconds.");
    expect(errorText(limited(1))).toBe("Too many requests. Try again in 1 second.");
    expect(errorText(limited())).toBe("Too many requests. Wait a moment and try again.");
  });

  it("retries a read after the wait the server asks for, unless it is long", () => {
    expect(shouldRetry(0, limited(5))).toBe(true);
    expect(retryDelay(0, limited(5))).toBe(5000);
    expect(shouldRetry(0, limited(300))).toBe(false);
    expect(shouldRetry(2, limited(5))).toBe(false);
    expect(shouldRetry(0, new ApiError(403, "x/forbidden", ""))).toBe(false);
    expect(shouldRetry(0, new ApiError(503, "x/unavailable", ""))).toBe(true);
    expect(shouldRetry(0, new ApiError(0, "network", ""))).toBe(true);
    expect(retryDelay(1, new Error("x"))).toBe(2000);
  });

  it("makes a query wait that long before asking again", async () => {
    vi.useFakeTimers();
    const queryFn = vi.fn().mockRejectedValueOnce(limited(5)).mockResolvedValue("ok");
    const result = new QueryClient({ defaultOptions: { queries: { retry: shouldRetry, retryDelay } } }).fetchQuery({ queryKey: ["k"], queryFn });
    await vi.advanceTimersByTimeAsync(4900);
    expect(queryFn).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(200);
    await expect(result).resolves.toBe("ok");
    expect(queryFn).toHaveBeenCalledTimes(2);
  });
});
