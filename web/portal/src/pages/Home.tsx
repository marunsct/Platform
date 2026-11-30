// SPDX-License-Identifier: Apache-2.0
import { useState } from "react";
import { Navigate } from "@tanstack/react-router";
import { Plus } from "lucide-react";
import { useApp } from "../app/context";
import { canCreateTenant } from "../app/access";
import { CreateTenant } from "../app/CreateTenant";
import { preferred } from "../app/organisations";
import { useMe, useTenants } from "../app/queries";
import { LoadingRows, PageHeader, QueryView } from "../app/states";
import { chosenInSession, lastTenant } from "../app/theme";
import { Button, EmptyState } from "../ui";

export function HomePage() {
  const tenants = useTenants();
  const me = useMe().data;
  const operator = !!me?.operator;
  const sid = useApp().auth.identity()?.sid;
  const signup = canCreateTenant(me);
  const [creating, setCreating] = useState(false);
  if (tenants.isPending) return <LoadingRows rows={2} />;
  if (tenants.data?.length) {
    // several: asked once per sign-in session, then the one used last
    const ask = tenants.data.length > 1 && !!sid && sid !== chosenInSession();
    const target = ask ? undefined : preferred(tenants.data, lastTenant());
    return target ? <Navigate to="/t/$tid" params={{ tid: target.id }} replace /> : <Navigate to="/organisations" replace />;
  }
  if (tenants.isSuccess && operator) return <Navigate to="/operator" replace />;
  return (
    <>
      <PageHeader title="Welcome" />
      <QueryView query={tenants}>
        {() => (
          <EmptyState
            illustration="people"
            size="page"
            title="You are not in any organisation yet"
            action={
              signup ? (
                <Button variant="primary" icon={<Plus className="size-3.5" />} onClick={() => setCreating(true)}>
                  Create an organisation
                </Button>
              ) : undefined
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
