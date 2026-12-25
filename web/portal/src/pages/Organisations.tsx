// SPDX-License-Identifier: Apache-2.0
// The person's organisations at full width (technical specification §5.3): what Home shows once per sign-in to people
// who have several, and where links to "choose an organisation" lead.
import { lazy, Suspense, useEffect, useRef, useState, type ReactNode } from "react";
import { Link, Navigate } from "@tanstack/react-router";
import { ExternalLink, Plus, Server } from "lucide-react";
import { useApp } from "../app/context";
import { canCreateTenant } from "../app/access";
import { CreateTenant } from "../app/CreateTenant";
import { matching, preferred, SEARCH_ABOVE } from "../app/organisations";
import { externalPortal } from "../app/portalAddress";
import { useMe, useTenants } from "../app/queries";
import { Card, PageHeader, QueryView } from "../app/states";
import { lastTenant, rememberSession, rememberTenant } from "../app/theme";
import { TenantStatus } from "../operator/status";
import { Badge, Button, Input, Seal } from "../ui";
import type { MyTenant } from "../lib/types";
import { t } from "../i18n";

const WaitingApprovals = lazy(() => import("../app/WaitingApprovals").then((m) => ({ default: m.WaitingApprovals })));

const row = "flex min-h-14 items-center gap-3 px-4 py-2 text-body hover:bg-bg-muted";

/**
 * One organisation; with focus, the page starts on it, so that Enter continues. It leads where the person lands there:
 * a member to its portal (Matura's or its own), an owner or admin to its home.
 */
function Entry({ org, focus, children }: { org: MyTenant; focus: boolean; children: ReactNode }) {
  const ref = useRef<HTMLAnchorElement>(null);
  const [first] = useState(focus); // where the page starts, not wherever typing leaves it
  useEffect(() => {
    if (first) ref.current?.focus();
  }, [first]);
  const member = org.tenant_role === "member";
  const own = member ? externalPortal(org) : undefined;
  if (own) {
    return (
      <a ref={ref} href={own} rel="noopener noreferrer" onClick={() => rememberTenant(org.id)} className={row}>
        {children}
        <ExternalLink aria-label={t("its own portal")} className="size-4 shrink-0 text-fg-subtle" />
      </a>
    );
  }
  return member ? (
    <Link ref={ref} to="/o/$slug" params={{ slug: org.slug }} className={row}>
      {children}
    </Link>
  ) : (
    <Link ref={ref} to="/t/$tid" params={{ tid: org.id }} className={row}>
      {children}
    </Link>
  );
}

export function OrganisationsPage() {
  const tenants = useTenants();
  const me = useMe().data;
  const { auth } = useApp();
  const [typed, setTyped] = useState("");
  const [creating, setCreating] = useState(false);
  const sid = auth.identity()?.sid;
  useEffect(() => rememberSession(sid), [sid]); // asked once per sign-in
  if (me && !me.operator && tenants.data?.length === 0) return <Navigate to="/" replace />;
  return (
    <>
      <PageHeader
        title={t("Organisations")}
        description={t("Choose the organisation to open.")}
        actions={
          canCreateTenant(me) ? (
            <Button icon={<Plus className="size-3.5" />} onClick={() => setCreating(true)}>
              {t("Create organisation")}
            </Button>
          ) : undefined
        }
      />
      <Suspense fallback={null}>
        <WaitingApprovals />
      </Suspense>
      <CreateTenant open={creating} onClose={() => setCreating(false)} />
      <QueryView query={tenants}>
        {(list) => {
          const shown = matching(list, typed);
          const first = preferred(list, lastTenant())?.id;
          return (
            <div className="flex max-w-form flex-col gap-3">
              {list.length > SEARCH_ABOVE ? (
                <div className="flex flex-col gap-1.5">
                  <Input type="search" aria-label={t("Search organisations")} placeholder={t("Search by name or address name")} value={typed} onChange={(e) => setTyped(e.target.value)} />
                  <p role="status" className="text-small text-fg-muted">
                    {shown.length ? t("Organisations shown: {n}", { n: shown.length }) : t("No organisation matches your search.")}
                  </p>
                </div>
              ) : null}
              <Card>
                <ul aria-label={t("Organisations")} className="divide-y divide-border">
                  {me?.operator ? (
                    <li>
                      <Link to="/operator" className={row}>
                        <Seal name={t("Installation")} id="installation">
                          <Server />
                        </Seal>
                        <span className="min-w-0 flex-1 truncate font-medium text-fg">{t("Installation")}</span>
                        <span className="text-small text-fg-muted">{t("operator pages")}</span>
                      </Link>
                    </li>
                  ) : null}
                  {shown.map((org) => (
                    <li key={org.id}>
                      <Entry org={org} focus={org.id === first}>
                        <Seal name={org.name} id={org.id} />
                        <span className="min-w-0 flex-1">
                          <span className="block truncate font-medium text-fg">{org.name}</span>
                          <span className="block truncate font-mono text-small text-fg-muted">{org.slug}</span>
                        </span>
                        {org.id === first ? <Badge tone="accent">{t("Last used")}</Badge> : null}
                        {org.kind === "personal" ? <Badge>{t("Personal")}</Badge> : null}
                        {org.status !== "active" ? <TenantStatus status={org.status} /> : null}
                        <span className="text-small text-fg-muted">{t(org.tenant_role)}</span>
                      </Entry>
                    </li>
                  ))}
                </ul>
              </Card>
              {list.length === 0 ? <p className="text-body text-fg-muted">{t("You are not a member of any organisation yet.")}</p> : null}
            </div>
          );
        }}
      </QueryView>
    </>
  );
}
