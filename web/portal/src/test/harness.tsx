// SPDX-License-Identifier: Apache-2.0
// Renders the whole portal at one address in jsdom, against a fake maturad. Test files that use it start with
// "// @vitest-environment jsdom".
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router";
import { cleanup, render } from "@testing-library/react";
import { afterEach, vi } from "vitest";
import { AppContext } from "../app/context";
import { STALE_MS } from "../app/queries";
import { makeRouter } from "../app/router";
import { createApiClient } from "../lib/api";
import type { Auth, PortalConfig } from "../lib/auth";
import { endpoints } from "../lib/endpoints";
import { ToastProvider } from "../ui";

// jsdom has the <dialog> element but none of its behaviour
HTMLDialogElement.prototype.showModal = function () {
  this.open = true;
};
HTMLDialogElement.prototype.close = function () {
  this.open = false;
  this.dispatchEvent(new Event("close"));
};
window.scrollTo = () => {};
afterEach(cleanup);

/** raw is sent as it is, as a stream is; body is sent as JSON. */
export type Reply = { status?: number; body?: unknown; raw?: BodyInit; headers?: Record<string, string> };
/** Keys are "METHOD /path" without the query string. */
export type Routes = Record<string, Reply | ((body: unknown, search: URLSearchParams, headers: Headers) => Reply)>;

type Item = Record<string, unknown>;

/** A page of the items as maturad gives one: `limit` of them (100) after `cursor`, and `count` when it is asked for. */
function pageOf(items: Item[], search: URLSearchParams): Item {
  const from = Number(search.get("cursor") ?? 0);
  const to = from + Number(search.get("limit") ?? 100);
  return { items: items.slice(from, to), ...(to < items.length ? { next_cursor: String(to) } : {}), ...(search.get("count") === "true" ? { count: items.length } : {}) };
}
const holds = (search: URLSearchParams, ...texts: unknown[]) => texts.join(" ").toLowerCase().includes((search.get("q") ?? "").toLowerCase());
const is = (search: URLSearchParams, name: string, value: unknown) => !search.get(name) || search.get(name) === value;
const names = (search: URLSearchParams, id: unknown) => !search.get("user_id") || search.get("user_id")!.split(",").includes(String(id));

/** GET …/members of an organisation with these people: the filters and pages of maturad (internal/api/handlers.go). */
export const membersRoute = (list: Item[]) => (_body: unknown, s: URLSearchParams): Reply => ({
  body: pageOf(list.filter((m) => holds(s, m.display_name, m.email) && is(s, "role", m.tenant_role) && is(s, "status", m.status) && is(s, "source", m.source ?? "other") && names(s, m.user_id)), s),
});

/** GET …/grants, likewise. */
export const grantsRoute = (list: Item[]) => (_body: unknown, s: URLSearchParams): Reply => ({
  body: pageOf(list.filter((g) => is(s, "app", g.app) && is(s, "earlier_rule", g.earlier_rule) && names(s, g.subject_id)), s),
});

/** GET …/invitations, likewise. */
export const invitationsRoute = (list: Item[]) => (_body: unknown, s: URLSearchParams): Reply => {
  const before = Date.parse(s.get("expires_before") ?? "");
  const found = list.filter((i) => holds(s, i.email) && !(Date.parse(String(i.expires_at)) >= before));
  const states = Object.fromEntries(["pending", "accepted", "expired", "revoked"].map((state) => [state, found.filter((i) => i.state === state).length]));
  return { body: { ...pageOf(found.filter((i) => is(s, "state", i.state)), s), ...(s.get("count") === "true" ? { states } : {}) } };
};

export const problem = (status: number, code: string, detail: string, headers?: Record<string, string>): Reply => ({
  status,
  headers,
  body: { type: `urn:matura:problem:${code}`, title: code, status, detail },
});

export type Role = "owner" | "admin" | "member";

/** The replies every page needs: who is signed in and their organisation "t1". */
export function signedIn(role: Role | null, operator = false): Routes {
  const tenant = { id: "t1", slug: "acme", name: "Acme", kind: "company", status: "active", plan: null, data_mode_default: "shared", version: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" };
  return {
    "GET /v1/me": { body: { user: { id: "u1", email: "ann@acme.test", display_name: "Ann" }, operator } },
    "GET /v1/me/tenants": { body: { items: role ? [{ ...tenant, tenant_role: role }] : [] } },
    "GET /v1/me/approvals": { body: { items: [] } }, // asked where people land
    "GET /v1/tenants": { body: { items: [tenant] } },
    "GET /v1/tenants/t1": { body: tenant },
  };
}

/** prefetch turns the router's loaders on, as in the portal; without it each page asks for what it shows itself. */
export function renderPortal(
  path: string,
  routes: Routes,
  auth: Partial<Auth> = {},
  { prefetch = false, config = { auth: "dev", issuer: "", client_id: "" } }: { prefetch?: boolean; config?: PortalConfig } = {},
) {
  const calls: string[] = [];
  const fakeAuth: Auth = {
    kind: "dev",
    headers: async () => ({}),
    reauthenticate: vi.fn(() => true),
    identity: () => null,
    signOut: vi.fn(),
    stepUp: vi.fn(),
    steppedUp: () => false,
    login: vi.fn(() => new Promise<never>(() => {})), // the browser leaves
    returned: () => null,
    returnHandled: () => {},
    ...auth,
  };
  const api = createApiClient({
    auth: fakeAuth,
    fetch: (async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const key = `${init?.method ?? "GET"} ${url.split("?")[0]}`;
      calls.push(`${init?.method ?? "GET"} ${url}`);
      const r = routes[key];
      const headers = new Headers(init?.headers);
      const sent = init?.body && (headers.get("Content-Type") === "application/json" ? JSON.parse(String(init.body)) : String(init.body));
      const reply = typeof r === "function" ? r(sent || undefined, new URL(url, "http://x").searchParams, headers) : (r ?? problem(404, "not-found", "not found"));
      const status = reply.status ?? 200;
      return new Response(status === 204 ? null : (reply.raw ?? JSON.stringify(reply.body ?? {})), { status, headers: reply.headers });
    }) as typeof fetch,
  });
  // with loaders: fresh for as long as the portal keeps it, so that what a loader fetched is not asked for again
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: prefetch ? STALE_MS : 0 }, mutations: { retry: false } } });
  const ep = endpoints(api);
  const router = makeRouter(createMemoryHistory({ initialEntries: ["/portal" + path] }), prefetch ? { queryClient: qc, ep } : {});
  const view = render(
    <AppContext.Provider value={{ config, auth: fakeAuth, ep }}>
      <QueryClientProvider client={qc}>
        <ToastProvider>
          <RouterProvider router={router} />
        </ToastProvider>
      </QueryClientProvider>
    </AppContext.Provider>,
  );
  return { ...view, calls, auth: fakeAuth, router, qc };
}
