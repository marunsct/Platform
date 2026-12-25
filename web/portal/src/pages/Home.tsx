// SPDX-License-Identifier: Apache-2.0
import { lazy, Suspense, useEffect, useState } from "react";
import { Navigate } from "@tanstack/react-router";
import { Plus } from "lucide-react";
import { useApp } from "../app/context";
import { canCreateTenant } from "../app/access";
import { preferred } from "../app/organisations";
import { externalPortal, leaveFor } from "../app/portalAddress";
import { useMe, useTenants } from "../app/queries";
import { LoadingRows, PageHeader, QueryView } from "../app/states";
import { chosenInSession, lastTenant } from "../app/theme";
import { Button, EmptyState } from "../ui";
import { space, t } from "../i18n";
import { parts } from "../i18nParts";

const CreateTenant = lazy(() => import("../app/CreateTenant").then((m) => ({ default: m.CreateTenant })));

/** A member of an organisation with a portal of its own goes there. */
function Leaving({ to, name }: { to: string; name: string }) {
  useEffect(() => leaveFor(to), [to]);
  return (
    <>
      <PageHeader title={t("Opening {name}'s portal", { name })} />
      <p className="text-body text-fg-muted">
        {parts(t("If nothing happens, {link}."), {
          link: (
            <a href={to} rel="noopener noreferrer" className="rounded-sm text-accent-text underline">
              {t("open the portal")}
            </a>
          ),
        })}
      </p>
    </>
  );
}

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
    if (!target) return <Navigate to="/organisations" replace />;
    // owners and admins land on the organisation's home, members on its portal
    if (target.tenant_role !== "member") return <Navigate to="/t/$tid" params={{ tid: target.id }} replace />;
    const own = externalPortal(target);
    return own ? <Leaving to={own} name={target.name} /> : <Navigate to="/o/$slug" params={{ slug: target.slug }} replace />;
  }
  if (tenants.isSuccess && operator) return <Navigate to="/operator" replace />;
  return (
    <>
      <PageHeader title={t("Welcome")} />
      <QueryView query={tenants}>
        {() => (
          <EmptyState
            illustration="people"
            size="page"
            title={t("You are not in any organisation yet")}
            action={
              signup ? (
                <Button variant="primary" icon={<Plus className="size-3.5" />} onClick={() => setCreating(true)}>
                  {t("Create an organisation")}
                </Button>
              ) : undefined
            }
          >
            {t("If your company already uses Matura, ask an admin to invite you.")}
            {signup ? space + t("Or create an organisation for your team.") : ""}
          </EmptyState>
        )}
      </QueryView>
      {creating ? (
        <Suspense fallback={null}>
          <CreateTenant open onClose={() => setCreating(false)} />
        </Suspense>
      ) : null}
    </>
  );
}
