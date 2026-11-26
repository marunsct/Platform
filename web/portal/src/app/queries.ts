// SPDX-License-Identifier: Apache-2.0
import { useQuery } from "@tanstack/react-query";
import { useParams } from "@tanstack/react-router";
import { useApp } from "./context";
import { permissions } from "../lib/permissions";

export const keys = {
  me: ["me"] as const,
  tenants: ["tenants"] as const,
  apps: ["apps"] as const,
  tenant: (tid: string) => ["tenant", tid] as const,
  members: (tid: string) => ["tenant", tid, "members"] as const,
  memberSessions: (tid: string, uid: string) => ["tenant", tid, "members", uid, "sessions"] as const,
  invitations: (tid: string) => ["tenant", tid, "invitations"] as const,
  tenantApps: (tid: string) => ["tenant", tid, "apps"] as const,
  grants: (tid: string) => ["tenant", tid, "grants"] as const,
  workspaces: (tid: string) => ["tenant", tid, "workspaces"] as const,
  agents: (tid: string) => ["tenant", tid, "agents"] as const,
  audit: (tid: string) => ["tenant", tid, "audit", "events"] as const,
  auditSinks: (tid: string) => ["tenant", tid, "audit", "sinks"] as const,
  auditVerify: (tid: string) => ["tenant", tid, "audit", "verify"] as const,
  scimTokens: (tid: string) => ["tenant", tid, "scim", "tokens"] as const,
  groupMappings: (tid: string) => ["tenant", tid, "scim", "mappings"] as const,
  domains: (tid: string) => ["tenant", tid, "domains"] as const,
  sso: (tid: string) => ["tenant", tid, "sso"] as const,
  securityPolicy: (tid: string) => ["tenant", tid, "security-policy"] as const,
  supportAccess: (tid: string) => ["tenant", tid, "support-access"] as const,
  entitlements: (tid: string) => ["tenant", tid, "entitlements"] as const,
  roles: (app: string) => ["roles", app] as const,
  // not under ["tenant", tid]: those are reset when support access starts or ends
  operatorSupport: (tid: string) => ["support", "operator", tid] as const,
};

export function useMe() {
  const { ep } = useApp();
  return useQuery({ queryKey: keys.me, queryFn: ep.me, staleTime: 60_000 });
}

/** The organisations the signed-in user belongs to, operators included: they reach other tenants from the operator area. */
export function useTenants() {
  const { ep } = useApp();
  const me = useMe();
  return useQuery({ queryKey: keys.tenants, enabled: me.isSuccess, staleTime: 60_000, queryFn: ep.myTenants });
}

export function useTenantId(): string {
  return useParams({ strict: false, select: (p: { tid?: string }) => p.tid ?? "" });
}

/** The current tenant and what the signed-in user may do in it. */
export function useCurrentTenant() {
  const tid = useTenantId();
  const tenants = useTenants();
  const me = useMe();
  const entry = tenants.data?.find((t) => t.id === tid);
  const operator = !!me.data?.operator;
  const role = entry?.tenant_role ?? (operator ? "operator" : undefined);
  return {
    tid,
    entry,
    role,
    /** True until the role is known; nothing is allowed or refused before then. */
    loading: tenants.isPending,
    ...permissions(role, operator),
    operator,
    meId: me.data?.user.id,
  };
}
