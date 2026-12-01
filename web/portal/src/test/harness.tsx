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
export type Routes = Record<string, Reply | ((body?: unknown) => Reply)>;

export const problem = (status: number, code: string, detail: string, headers?: Record<string, string>): Reply => ({
  status,
  headers,
  body: { type: `https://matura.dev/problems/${code}`, title: code, status, detail },
});

export type Role = "owner" | "admin" | "member";

/** The replies every page needs: who is signed in and their organisation "t1". */
export function signedIn(role: Role | null, operator = false): Routes {
  const tenant = { id: "t1", slug: "acme", name: "Acme", kind: "company", status: "active", plan: null, data_mode_default: "shared", version: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" };
  return {
    "GET /v1/me": { body: { user: { id: "u1", email: "ann@acme.test", display_name: "Ann" }, operator } },
    "GET /v1/me/tenants": { body: { items: role ? [{ ...tenant, tenant_role: role }] : [] } },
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
      const reply = typeof r === "function" ? r(init?.body ? JSON.parse(String(init.body)) : undefined) : (r ?? problem(404, "not-found", "not found"));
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
