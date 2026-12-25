// SPDX-License-Identifier: Apache-2.0
import { Link, useParams } from "@tanstack/react-router";
import { lazy, Suspense, useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { Download, ExternalLink } from "lucide-react";
import { useApp } from "../app/context";
import { useRailCollapsed, useThemeChoice } from "../app/preferences";
import { useMe, useTenants } from "../app/queries";
import { save } from "../app/save";
import { LoadingRows, PageHeader, QueryView, errorText } from "../app/states";
import { setSingleKeys, useSingleKeys } from "../app/shortcuts";
import { SignInMethods } from "../app/SignInMethods";
import { ApiError } from "../lib/api";
import type { MyTenant, User } from "../lib/types";
import { Avatar, Badge, Button, Card, ConfirmDialog, DataTable, DescriptionList, EmptyState, RadioCards, Seal, Section, Switch, useToast, type Column } from "../ui";
import { usePageSearch } from "./usePageSearch";

const WaitingApprovals = lazy(() => import("../app/WaitingApprovals").then((m) => ({ default: m.WaitingApprovals })));
const Approvals = lazy(() => import("./account/Approvals").then((m) => ({ default: m.Approvals })));

const ApiKeys = lazy(() => import("./account/ApiKeys").then((m) => ({ default: m.ApiKeys })));
const Clients = lazy(() => import("./account/Clients").then((m) => ({ default: m.Clients })));

const textLink = "inline-flex items-center gap-1 rounded-sm text-body text-accent-text hover:underline";
const keycloak = (issuer: string) => issuer.replace(/\/$/, "") + "/account";

/**
 * The account's security: whether the person has a second factor, and where to manage or remove it (Keycloak's account
 * page). Shown only where maturad can tell (it asks Keycloak); nothing when it cannot.
 */
export function SecurityRows() {
  const { ep, config } = useApp();
  const mfa = useQuery({ queryKey: ["me", "mfa"], queryFn: ep.myMFA, enabled: config.auth === "oidc", retry: false });
  if (!mfa.data) return null;
  const { configured, required, required_by } = mfa.data;
  const manage = config.issuer ? keycloak(config.issuer) + "/account-security/signing-in" : "";
  return (
    <Section title="Security">
      <Card className="p-4 text-body" role="region" aria-label="Second factor">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <span className="flex items-center gap-2 text-fg">
            Second factor: <Badge tone={configured ? "success" : "neutral"}>{configured ? "on" : "off"}</Badge>
          </span>
          {manage ? (
            <a href={manage} className={textLink}>
              {configured ? "Manage or remove" : "Set one up"} <ExternalLink className="size-3.5" aria-hidden />
            </a>
          ) : null}
        </div>
        {required && configured ? (
          <p className="mt-2 text-small text-fg-muted">
            An organisation of yours requires a second factor{required_by.length ? ` (${required_by.join(", ")})` : ""}: removing yours only leads to setting one up again at
            your next sign-in.
          </p>
        ) : null}
      </Card>
    </Section>
  );
}

/** The choices about this browser, which the user menu offers too. */
function Appearance() {
  const [theme, pick] = useThemeChoice();
  const single = useSingleKeys();
  const [collapsed, fold] = useRailCollapsed();
  return (
    <Section title="Appearance" description="Kept in this browser.">
      <Card className="flex flex-col gap-5 p-4">
        <RadioCards
          label="Theme"
          value={theme}
          onChange={pick}
          options={[
            { value: "light", label: "Light" },
            { value: "dark", label: "Dark" },
            { value: "system", label: "System" },
          ]}
        />
        <Switch label="Single-key shortcuts" description="Go to pages and open search by pressing letters." checked={single} onChange={setSingleKeys} />
        <Switch label="Collapsed sidebar" description="Show the navigation as icons on a wide screen." checked={collapsed} onChange={fold} />
      </Card>
    </Section>
  );
}

/** The person's own copy of what Matura holds about them, and the end of their account. */
function MyData({ user }: { user: User }) {
  const { ep, auth } = useApp();
  const toast = useToast();
  const tenants = useTenants();
  const [asking, setAsking] = useState(false);
  const download = useMutation({
    mutationFn: () => ep.client.download("/v1/me/export"),
    onSuccess: (file) => save(file, "matura-my-data.json"),
    onError: (e) => toast.error("Couldn't download your data", errorText(e)),
  });
  const remove = useMutation({ mutationFn: () => ep.client.del("/v1/me"), onSuccess: () => auth.signOut() });
  const refusal = (e: Error) => {
    if (!(e instanceof ApiError) || e.code !== "last-owner") return errorText(e);
    const names = (e.tenants ?? []).map((id) => tenants.data?.find((t) => t.id === id)?.name ?? id);
    return `You are the last owner of ${names.join(", ") || "an organisation"}. Make someone else an owner first, or delete the organisation.`;
  };
  return (
    <Section title="Your data" description="What Matura holds about you. What an app holds about you is that app's to give.">
      <Card className="flex flex-wrap items-center justify-between gap-3 p-4">
        <Button icon={<Download aria-hidden className="size-3.5" />} loading={download.isPending} onClick={() => download.mutate()}>
          Download my data
        </Button>
        <Button
          variant="danger-ghost"
          onClick={() => {
            remove.reset();
            setAsking(true);
          }}
        >
          Delete my account
        </Button>
      </Card>
      <ConfirmDialog
        open={asking}
        onClose={() => setAsking(false)}
        onConfirm={() => remove.mutate()}
        loading={remove.isPending || remove.isSuccess}
        danger
        title="Delete your account?"
        description="This happens at once and cannot be undone."
        consequences={[
          "You leave every organisation and lose every role.",
          "Your name and address are removed here, and your sign-in is deleted.",
          "The apps you used are told to erase what they hold about you.",
        ]}
        confirmText={user.email ?? user.id}
        confirmLabel="Delete my account"
        error={remove.error && refusal(remove.error)}
      />
    </Section>
  );
}

const columns: Column<MyTenant>[] = [
  {
    id: "organisation",
    header: "Organisation",
    priority: 1,
    cell: (t) => (
      <div className="flex min-w-0 items-center gap-3 py-1">
        <Seal name={t.name} id={t.id} />
        <div className="min-w-0">
          <div className="font-medium break-words text-fg">{t.name}</div>
          <div className="font-mono text-small break-all text-fg-muted">{t.slug}</div>
        </div>
      </div>
    ),
  },
  { id: "role", header: "Your role", cell: (t) => <Badge tone={t.tenant_role === "member" ? "neutral" : "accent"}>{t.tenant_role}</Badge> },
  {
    id: "open",
    header: <span className="sr-only">Open</span>,
    label: "",
    align: "right",
    className: "w-24",
    cell: (t) => (
      <Link to="/t/$tid" params={{ tid: t.id }} className={textLink}>
        Open
      </Link>
    ),
  },
];

export function AccountPage() {
  const { config } = useApp();
  const me = useMe();
  const tenants = useTenants();
  const [{ approval }] = usePageSearch<{ approval?: string }>();
  const slug = useParams({ strict: false, select: (p) => (p as { slug?: string }).slug });
  return (
    <>
      <PageHeader title="My account" description="Your profile as Matura knows it, and the organisations you belong to." />
      {approval ? null : (
        <Suspense fallback={null}>
          <WaitingApprovals slug={slug} />
        </Suspense>
      )}
      <div className="flex flex-col gap-8">
        {approval ? (
          <Suspense fallback={<LoadingRows rows={2} />}>
            <Approvals asked={String(approval)} />
          </Suspense>
        ) : null}
        <QueryView query={me} rows={2}>
          {({ user, operator }) => {
            const name = user.display_name || user.email || "You";
            return (
              <Card>
                <div className="flex flex-wrap items-center gap-3 border-b border-border p-4">
                  <Avatar name={name} id={user.id} size="lg" />
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2 font-medium text-fg">
                      {name} {operator ? <Badge tone="accent">operator</Badge> : null}
                    </div>
                    <div className="text-small break-all text-fg-muted">{user.email ?? "no email"}</div>
                  </div>
                  {config.auth === "oidc" && config.issuer ? (
                    <a href={keycloak(config.issuer)} className={textLink}>
                      Edit profile and security <ExternalLink className="size-3.5" aria-hidden />
                    </a>
                  ) : null}
                </div>
                <DescriptionList
                  items={[
                    {
                      label: "Email",
                      value: (
                        <span className="flex flex-wrap items-center justify-end gap-2 break-all">
                          {user.email ?? "—"} {user.email ? <Badge tone={user.email_verified ? "success" : "warning"}>{user.email_verified ? "verified" : "not verified"}</Badge> : null}
                        </span>
                      ),
                    },
                    { label: "Display name", value: user.display_name ?? "—" },
                    { label: "Language", value: user.locale ?? "browser default" },
                    { label: "Status", value: <Badge tone={user.status === "active" ? "success" : "warning"}>{user.status}</Badge> },
                    { label: "User id", value: user.id, copy: user.id, mono: true },
                  ]}
                />
              </Card>
            );
          }}
        </QueryView>
        <SignInMethods />
        <SecurityRows />
        <Section title="My organisations">
          <QueryView query={tenants} rows={2}>
            {(mine) => (
              <DataTable
                label="My organisations"
                columns={columns}
                rows={mine}
                rowKey={(t) => t.id}
                empty={
                  <EmptyState illustration="people" title="You are not in any organisation yet">
                    Ask an admin to invite you, or open an invitation link from your email.
                  </EmptyState>
                }
              />
            )}
          </QueryView>
        </Section>
        <Suspense fallback={null}>
          <ApiKeys />
        </Suspense>
        <Suspense fallback={null}>
          <Clients />
        </Suspense>
        <Appearance />
        {me.data ? <MyData user={me.data.user} /> : null}
      </div>
    </>
  );
}
