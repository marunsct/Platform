// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it, vi } from "vitest";
import { ApiError, createApiClient } from "./api";
import { endpoints } from "./endpoints";

function client(responder: (url: string, init: RequestInit) => Response | Promise<Response>) {
  const calls: Array<{ url: string; init: RequestInit }> = [];
  const auth = { headers: vi.fn(async () => ({ Authorization: "Bearer t" })), reauthenticate: vi.fn(() => true) };
  const api = createApiClient({
    auth,
    fetch: (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init: init! });
      return responder(String(input), init!);
    }) as typeof fetch,
    idempotencyKey: () => "key-1",
  });
  return { api, calls, auth, ep: endpoints(api) };
}

const problem = (status: number, type: string, detail: string) =>
  new Response(JSON.stringify({ type: `urn:matura:problem:${type}`, title: "x", status, detail }), {
    status,
    headers: { "Content-Type": "application/problem+json" },
  });

describe("api client", () => {
  it("reads every page of a list, so none is cut without a sign", async () => {
    const pages: Record<string, unknown> = {
      "": { items: [{ user_id: "u1" }, { user_id: "u2" }], next_cursor: "c2" },
      c2: { items: [{ user_id: "u3" }], next_cursor: "c3" },
      c3: { items: [{ user_id: "u4" }] },
    };
    const { ep, calls } = client((url) => new Response(JSON.stringify(pages[new URL(url, "http://x").searchParams.get("cursor") ?? ""])));
    expect((await ep.members("t1")).map((m) => m.user_id)).toEqual(["u1", "u2", "u3", "u4"]);
    expect(calls.map((c) => c.url)).toEqual(["/v1/tenants/t1/members?limit=1000", "/v1/tenants/t1/members?limit=1000&cursor=c2",
      "/v1/tenants/t1/members?limit=1000&cursor=c3"]);
    // a list with fields besides its items keeps the first page's
    const links = client((url) => new Response(JSON.stringify(new URL(url, "http://x").searchParams.get("cursor")
      ? { allowed: false, items: [{ id: "l2" }] } : { allowed: true, max_uses: 5, items: [{ id: "l1" }], next_cursor: "n" })));
    const got = await links.ep.signupLinks("t1");
    expect(got.allowed).toBe(true);
    expect(got.items.map((l) => l.id)).toEqual(["l1", "l2"]);
  });

  it("sends auth headers and unwraps item lists", async () => {
    const { ep, calls } = client(() => new Response(JSON.stringify({ items: [{ user_id: "u1" }] })));
    expect(await ep.members("t1")).toEqual([{ user_id: "u1" }]);
    expect(calls[0].url).toBe("/v1/tenants/t1/members?limit=1000");
    expect(calls[0].init.method).toBe("GET");
    expect((calls[0].init.headers as Record<string, string>).Authorization).toBe("Bearer t");
  });

  it("adds an Idempotency-Key to POSTs and a JSON body", async () => {
    const { ep, calls } = client(() => new Response(JSON.stringify({ id: "w1" }), { status: 201 }));
    await ep.createWorkspace("t1", "Design");
    const h = calls[0].init.headers as Record<string, string>;
    expect(h["Idempotency-Key"]).toBe("key-1");
    expect(h["Content-Type"]).toBe("application/json");
    expect(JSON.parse(String(calls[0].init.body))).toEqual({ name: "Design" });
  });

  it("puts the version in If-Match", async () => {
    const { ep, calls } = client(() => new Response(JSON.stringify({ id: "t1" })));
    await ep.renameTenant("t1", "Acme", 7);
    expect((calls[0].init.headers as Record<string, string>)["If-Match"]).toBe('"7"');
    expect((calls[0].init.headers as Record<string, string>)["Idempotency-Key"]).toBeUndefined();
  });

  it("returns undefined for 204", async () => {
    const { ep } = client(() => new Response(null, { status: 204 }));
    await expect(ep.removeMember("t1", "u1")).resolves.toBeUndefined();
  });

  it("turns problem+json into ApiError", async () => {
    const { ep } = client(() => problem(403, "forbidden", "you do not have permission to do this"));
    const err = await ep.invitations("t1").catch((e) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(403);
    expect(err.code).toBe("forbidden");
    expect(err.forbidden).toBe(true);
    expect(err.message).toBe("you do not have permission to do this");
  });

  it("reads the problem's name from a URN, and from the earlier https form", () => {
    expect(new ApiError(409, "urn:matura:problem:tenant-suspended", "").code).toBe("tenant-suspended");
    expect(new ApiError(409, "https://matura.dev/problems/tenant-suspended", "").code).toBe("tenant-suspended");
  });

  it("keeps the status when the error body is not JSON", async () => {
    const { ep } = client(() => new Response("boom", { status: 502, statusText: "Bad Gateway" }));
    const err = await ep.me().catch((e) => e);
    expect(err.status).toBe(502);
    expect(err.message).toBe("Bad Gateway");
  });

  it("starts signing in again on 401", async () => {
    const { ep, auth } = client(() => problem(401, "unauthenticated", "token expired"));
    await expect(ep.me()).rejects.toMatchObject({ status: 401 });
    expect(auth.reauthenticate).toHaveBeenCalledOnce();
  });

  it("shows the server's reason once signing in again did not help", async () => {
    const { ep, auth } = client(() => problem(401, "unauthenticated", "audience not accepted"));
    auth.reauthenticate.mockReturnValue(false);
    const err = await ep.me().catch((e) => e);
    expect(err).toMatchObject({ status: 401, code: "session-rejected" });
    expect(err.message).toContain("audience not accepted");
  });

  it("leaves a 401 that asks for a newer sign-in to the caller", async () => {
    const { ep, auth } = client(
      () => new Response(JSON.stringify({ type: "urn:matura:problem:insufficient-user-authentication", detail: "sign in again", max_age: 300, acr_values: "2" }), { status: 401 }),
    );
    const err = await ep.unlinkMyIdentity("google").catch((e) => e);
    expect(err).toMatchObject({ status: 401, code: "insufficient-user-authentication", signIn: { maxAge: 300, acrValues: "2" } });
    expect(auth.reauthenticate).not.toHaveBeenCalled();
  });

  it("reports network failures as ApiError status 0", async () => {
    const { ep } = client(() => {
      throw new TypeError("fetch failed");
    });
    await expect(ep.me()).rejects.toMatchObject({ status: 0, code: "network" });
  });

  it("encodes the resend action and app slugs in paths", async () => {
    const { ep, calls } = client(() => new Response("{}"));
    await ep.resendInvitation("t1", "i1");
    await ep.enableApp("t1", "agent canvas");
    expect(calls.map((c) => `${c.init.method} ${c.url}`)).toEqual([
      "POST /v1/tenants/t1/invitations/i1:resend",
      "PUT /v1/tenants/t1/apps/agent%20canvas",
    ]);
  });
});
