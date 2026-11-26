// SPDX-License-Identifier: Apache-2.0
import { useState } from "react";
import { Link, Navigate } from "@tanstack/react-router";
import { Building2, Plus } from "lucide-react";
import { CreateTenant } from "../app/CreateTenant";
import { useMe, useTenants } from "../app/queries";
import { LoadingRows, PageHeader, QueryView } from "../app/states";
import { lastTenant } from "../app/theme";
import { Button, EmptyState } from "../ui";

export function HomePage() {
  const tenants = useTenants();
  const me = useMe().data;
  const operator = !!me?.operator;
  const signup = me?.tenant_signup === "open";
  const [creating, setCreating] = useState(false);
  if (tenants.isPending) return <LoadingRows rows={2} />;
  if (tenants.data?.length) {
    const last = lastTenant();
    const target = tenants.data.find((t) => t.id === last) ?? tenants.data[0]!;
    return <Navigate to="/t/$tid" params={{ tid: target.id }} replace />;
  }
  return (
    <>
      <PageHeader title="Welcome" />
      <QueryView query={tenants}>
        {() => (
          <EmptyState
            icon={<Building2 />}
            title="You are not in any organisation yet"
            action={
              <div className="flex items-center gap-3">
                {signup ? (
                  <Button variant="primary" icon={<Plus className="size-3.5" />} onClick={() => setCreating(true)}>
                    Create an organisation
                  </Button>
                ) : null}
                {operator ? (
                  <Link to="/operator" className="text-[13px] text-accent hover:underline">
                    Go to Installation
                  </Link>
                ) : null}
              </div>
            }
          >
            If your company already uses Matura, ask an admin to invite you.{signup ? " Or create an organisation for your team." : ""}
          </EmptyState>
        )}
      </QueryView>
      <CreateTenant open={creating} onClose={() => setCreating(false)} />
    </>
  );
}
