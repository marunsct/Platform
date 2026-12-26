// SPDX-License-Identifier: Apache-2.0
// What the operator's pages read first, under the keys operator/api.ts names and with the requests it makes. A chunk
// of its own, so that only operators download it. src/app/prefetch.test.tsx holds it to what the pages ask.
import { auditQuery, keys, queries, searchText } from "./queries";
import type { OperatorPage, OperatorParams, PortalRouterContext } from "./prefetch";
import { operatorKeys, USERS_PAGE } from "../operator/api";
import { query } from "../lib/endpoints";
import type { AuditPage, User } from "../lib/types";

/** A prefetch reads the first page only; the page itself knows how to ask for the next. */
const onePage = () => undefined;

type Items<T> = { items: T[] };

export function prefetchOperator(c: PortalRouterContext, page: OperatorPage, p: OperatorParams, search?: object): void {
  const { queryClient: qc, ep } = c;
  const get = <T>(path: string) => ep.client.get<T>(path);
  const read = (queryKey: readonly unknown[], queryFn: () => Promise<unknown>) => void qc.prefetchQuery({ queryKey, queryFn });
  const stats = () => read(operatorKeys.stats, () => get("/admin/v1/stats"));
  const apps = () => void qc.prefetchQuery(queries.apps(ep));
  const plans = () => read(operatorKeys.plans, () => get<Items<unknown>>("/admin/v1/plans").then((r) => r.items));
  switch (page) {
    case "dashboard":
      stats();
      apps();
      for (const status of ["suspended", "pending_deletion"]) read(operatorKeys.attention(status), () => get(`/admin/v1/tenants?${query({ status })}`));
      break;
    case "tenants": {
      const q = searchText(search, "q");
      const status = searchText(search, "status");
      const filter = query({ q, status });
      void qc.prefetchInfiniteQuery({
        queryKey: operatorKeys.tenants(q, status),
        initialPageParam: "",
        getNextPageParam: onePage,
        queryFn: () => get<{ next_cursor?: string }>(`/admin/v1/tenants${filter.size ? `?${filter}` : ""}`),
      });
      break;
    }
    case "deletions":
      void qc.prefetchInfiniteQuery({
        queryKey: operatorKeys.tenants("", "deleting"),
        initialPageParam: "",
        getNextPageParam: onePage,
        queryFn: () => get<{ next_cursor?: string }>(`/admin/v1/tenants?${query({ status: "deleting" })}`),
      });
      break;
    case "tenant": {
      // every section reads by the id in the address at once; the owner's invitation waits for the record
      const tid = p.tenantId;
      if (!tid) break;
      void qc.prefetchQuery(queries.tenant(ep, tid));
      read(operatorKeys.signupCounts(tid), () => ep.adminSignupCounts(tid));
      read(keys.operatorSupport(tid), () => ep.operatorSupport(tid));
      read(operatorKeys.entitlements(tid), () => get(`/v1/tenants/${encodeURIComponent(tid)}/entitlements`));
      void qc.prefetchQuery(queries.bindings(ep, tid));
      void qc.prefetchQuery(queries.securityPolicy(ep, tid));
      apps();
      break;
    }
    case "users": {
      const q = searchText(search, "q");
      void qc.prefetchInfiniteQuery({
        queryKey: operatorKeys.users(q),
        initialPageParam: "",
        getNextPageParam: onePage,
        queryFn: () => get<Items<User>>(`/admin/v1/users?${query({ q, after: "", limit: String(USERS_PAGE) })}`).then((r) => r.items),
      });
      break;
    }
    case "user":
      if (p.userId) read(operatorKeys.user(p.userId), () => get(`/admin/v1/users/${encodeURIComponent(p.userId!)}`));
      break;
    case "apps":
      apps();
      stats();
      break;
    case "app": {
      apps();
      const slug = p.slug;
      if (!slug) break;
      const path = `/admin/v1/apps/${encodeURIComponent(slug)}`;
      void qc.prefetchInfiniteQuery({ queryKey: operatorKeys.appTenants(slug), initialPageParam: "", getNextPageParam: onePage, queryFn: () => get(`/admin/v1/tenants?${query({ app: slug })}`) });
      read(keys.roles(slug), () => ep.roles(slug));
      read(operatorKeys.appSecrets(slug), () => get<Items<unknown>>(`${path}/secrets`).then((r) => r.items));
      read(operatorKeys.webhooks(slug), () => get<Items<unknown>>(`${path}/webhooks`).then((r) => r.items));
      // the data lifecycle section (its chunk loads with the page): the map, the level and the runs
      read(operatorKeys.appData(slug), () => get(`${path}/data`));
      read(operatorKeys.appIsolation(slug), () => get(`${path}/isolation`));
      void qc.prefetchInfiniteQuery({ queryKey: operatorKeys.appRuns(slug), initialPageParam: "", getNextPageParam: onePage, queryFn: () => get(`/admin/v1/data-runs?${query({ app: slug, limit: "25" })}`) });
      break;
    }
    case "plans":
      plans();
      break;
    case "services":
      read(operatorKeys.serviceInstances, () => get<Items<unknown>>("/admin/v1/service-instances").then((r) => r.items));
      break;
    case "assistant":
      read(operatorKeys.assistant, () => get("/admin/v1/assistant"));
      break;
    case "tokens":
      read(operatorKeys.tokens, () => get<Items<unknown>>("/admin/v1/operator-tokens").then((r) => r.items));
      break;
    case "audit":
      void qc.prefetchInfiniteQuery(
        queries.audit(operatorKeys.audit, (q) => get<AuditPage>(`/admin/v1/audit?${query({ tenant: "installation", limit: "50", include: "names", ...q })}`), auditQuery(search)),
      );
      break;
  }
}
