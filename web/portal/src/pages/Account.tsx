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
import { Avatar, Badge, Button, Card, ConfirmDialog, DataTable, DescriptionList, EmptyState, Field, RadioCards, Seal, Section, Select, Switch, useToast, type Column } from "../ui";
import { usePageSearch } from "./usePageSearch";
import { language, LANGUAGE_KEY, t } from "../i18n";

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
    <Section title={t("Security")}>
      <Card className="p-4 text-body" role="region" aria-label={t("Second factor")}>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <span className="flex items-center gap-2 text-fg">
            {t("Second factor:")} <Badge tone={configured ? "success" : "neutral"}>{configured ? t("on") : t("off")}</Badge>
          </span>
          {manage ? (
            <a href={manage} className={textLink}>
              {configured ? t("Manage or remove") : t("Set one up")} <ExternalLink className="size-3.5" aria-hidden />
            </a>
          ) : null}
        </div>
        {required && configured ? (
          <p className="mt-2 text-small text-fg-muted">
            {required_by.length
              ? t("An organisation of yours requires a second factor ({organisations}): removing yours only leads to setting one up again at your next sign-in.", { organisations: required_by.join(", ") })
              : t("An organisation of yours requires a second factor: removing yours only leads to setting one up again at your next sign-in.")}
          </p>
        ) : null}
      </Card>
    </Section>
  );
}

// each in its own language, whatever the page's
const LANGUAGES: Record<string, string> = { en: "English", ja: "日本語" };

/** Keeps the choice in this browser and loads the page again in that language. */
function chooseLanguage(to: string) {
  try {
    localStorage.setItem(LANGUAGE_KEY, to);
  } catch {
    return; // a private window keeps nothing: the browser's languages go on deciding
  }
  location.reload();
}

/** The choices about this browser, which the user menu offers too. */
function Appearance() {
  const { languages } = useApp().config;
  const [theme, pick] = useThemeChoice();
  const single = useSingleKeys();
  const [collapsed, fold] = useRailCollapsed();
  return (
    <Section title={t("Appearance")} description={t("Kept in this browser.")}>
      <Card className="flex flex-col gap-5 p-4">
        <RadioCards
          label={t("Theme")}
          value={theme}
          onChange={pick}
          options={[
            { value: "light", label: t("Light") },
            { value: "dark", label: t("Dark") },
            { value: "system", label: t("System") },
          ]}
        />
        {languages && languages.length > 1 ? (
          <Field label={t("Language")} hint={t("For this browser. The sign-in pages follow it.")}>
            {(id) => (
              <Select id={id} value={language} onChange={(e) => chooseLanguage(e.target.value)} className="sm:w-48">
                {languages.map((l) => (
                  <option key={l} value={l} lang={l}>
                    {LANGUAGES[l] ?? l}
                  </option>
                ))}
              </Select>
            )}
          </Field>
        ) : null}
        <Switch label={t("Single-key shortcuts")} description={t("Go to pages and open search by pressing letters.")} checked={single} onChange={setSingleKeys} />
        <Switch label={t("Collapsed sidebar")} description={t("Show the navigation as icons on a wide screen.")} checked={collapsed} onChange={fold} />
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
    onError: (e) => toast.error(t("Couldn't download your data"), errorText(e)),
  });
  const remove = useMutation({ mutationFn: () => ep.client.del("/v1/me"), onSuccess: () => auth.signOut() });
  const refusal = (e: Error) => {
    if (!(e instanceof ApiError) || e.code !== "last-owner") return errorText(e);
    const names = (e.tenants ?? []).map((id) => tenants.data?.find((org) => org.id === id)?.name ?? id);
    return t("You are the last owner of {organisations}. Make someone else an owner first, or delete the organisation.", { organisations: names.join(", ") || t("an organisation") });
  };
  return (
    <Section title={t("Your data")} description={t("What Matura holds about you. What an app holds about you is that app's to give.")}>
      <Card className="flex flex-wrap items-center justify-between gap-3 p-4">
        <Button icon={<Download aria-hidden className="size-3.5" />} loading={download.isPending} onClick={() => download.mutate()}>
          {t("Download my data")}
        </Button>
        <Button
          variant="danger-ghost"
          onClick={() => {
            remove.reset();
            setAsking(true);
          }}
        >
          {t("Delete my account")}
        </Button>
      </Card>
      <ConfirmDialog
        open={asking}
        onClose={() => setAsking(false)}
        onConfirm={() => remove.mutate()}
        loading={remove.isPending || remove.isSuccess}
        danger
        title={t("Delete your account?")}
        description={t("This happens at once and cannot be undone.")}
        consequences={[
          t("You leave every organisation and lose every role."),
          t("Your name and address are removed here, and your sign-in is deleted."),
          t("The apps you used are told to erase what they hold about you."),
        ]}
        confirmText={user.email ?? user.id}
        confirmLabel={t("Delete my account")}
        error={remove.error && refusal(remove.error)}
      />
    </Section>
  );
}

const columns = (): Column<MyTenant>[] => [
  {
    id: "organisation",
    header: t("Organisation"),
    priority: 1,
    cell: (org) => (
      <div className="flex min-w-0 items-center gap-3 py-1">
        <Seal name={org.name} id={org.id} />
        <div className="min-w-0">
          <div className="font-medium break-words text-fg">{org.name}</div>
          <div className="font-mono text-small break-all text-fg-muted">{org.slug}</div>
        </div>
      </div>
    ),
  },
  { id: "role", header: t("Your role"), cell: (org) => <Badge tone={org.tenant_role === "member" ? "neutral" : "accent"}>{t(org.tenant_role)}</Badge> },
  {
    id: "open",
    header: <span className="sr-only">{t("Open")}</span>,
    label: "",
    align: "right",
    className: "w-24",
    cell: (org) => (
      <Link to="/t/$tid" params={{ tid: org.id }} className={textLink}>
        {t("Open")}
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
      <PageHeader title={t("My account")} description={t("Your profile as Matura knows it, and the organisations you belong to.")} />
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
            const name = user.display_name || user.email || t("You");
            return (
              <Card>
                <div className="flex flex-wrap items-center gap-3 border-b border-border p-4">
                  <Avatar name={name} id={user.id} size="lg" />
                  <div className="min-w-48 flex-1">
                    <div className="flex flex-wrap items-center gap-2 font-medium text-fg">
                      {name} {operator ? <Badge tone="accent">{t("operator")}</Badge> : null}
                    </div>
                    <div className="text-small break-all text-fg-muted">{user.email ?? t("no email")}</div>
                  </div>
                  {config.auth === "oidc" && config.issuer ? (
                    <a href={keycloak(config.issuer)} className={textLink}>
                      {t("Edit profile and security")} <ExternalLink className="size-3.5" aria-hidden />
                    </a>
                  ) : null}
                </div>
                <DescriptionList
                  items={[
                    {
                      label: t("Email"),
                      value: (
                        <span className="flex flex-wrap items-center justify-end gap-2 break-all">
                          {user.email ?? "—"} {user.email ? <Badge tone={user.email_verified ? "success" : "warning"}>{user.email_verified ? t("verified") : t("not verified")}</Badge> : null}
                        </span>
                      ),
                    },
                    { label: t("Display name"), value: user.display_name ?? "—" },
                    { label: t("Language"), value: user.locale ?? t("browser default") },
                    { label: t("Status"), value: <Badge tone={user.status === "active" ? "success" : "warning"}>{t(user.status)}</Badge> },
                    { label: t("User id"), value: user.id, copy: user.id, mono: true },
                  ]}
                />
              </Card>
            );
          }}
        </QueryView>
        <SignInMethods />
        <SecurityRows />
        <Section title={t("My organisations")}>
          <QueryView query={tenants} rows={2}>
            {(mine) => (
              <DataTable
                label={t("My organisations")}
                columns={columns()}
                rows={mine}
                rowKey={(org) => org.id}
                empty={
                  <EmptyState illustration="people" title={t("You are not in any organisation yet")}>
                    {t("Ask an admin to invite you, or open an invitation link from your email.")}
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
