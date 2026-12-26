// SPDX-License-Identifier: Apache-2.0
// What the portal puts in the command palette (§5.3): the pages of where one is, what the page shown and the shell can
// do, the organisation's apps and members, the other organisations, and for operators the server's own search for
// tenants and users. With it, the list of keyboard shortcuts. Loaded when first wanted.
import { useState } from "react";
import { useNavigate, useMatches } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight, Bot, Building2, ExternalLink, FolderKanban, Keyboard, Layers, LayoutList, Server, Sparkles, UserPlus, UserRound, Zap } from "lucide-react";
import { useAssistantOpener } from "./assistant";
import { useCollections } from "./collections";
import { usePageCommands } from "./commands";
import { useApp } from "./context";
import { launchHref, useLauncher } from "./Launcher";
import { OPERATOR_NAV, TENANT_NAV, tenantNav } from "./nav";
import { pageIn } from "./organisations";
import { keys, queries, useCurrentTenant, useMe, useTenants } from "./queries";
import { useInOperatorArea, useNavTenant } from "./Rail";
import { isMac, useSingleKeys } from "./shortcuts";
import { rememberTenant } from "./theme";
import { useDebounced } from "./useDebounced";
import { query } from "../lib/endpoints";
import { permissions } from "../lib/permissions";
import type { Tenant, User } from "../lib/types";
import { CommandPalette, type Command } from "../ui/CommandPalette";
import { Dialog, Kbd } from "../ui";
import { t } from "../i18n";

export function PortalPalette({ open, onClose, onShortcuts }: { open: boolean; onClose: () => void; onShortcuts: () => void }) {
  // what depends on the person's typing starts afresh each time
  const [typed, setTyped] = useState("");
  if (!open && typed) setTyped("");
  const { commands, loading } = useCommands(open, typed.trim(), onShortcuts);
  return <CommandPalette open={open} onClose={onClose} commands={commands} onQueryChange={setTyped} loading={loading} />;
}

function useCommands(open: boolean, typed: string, onShortcuts: () => void): { commands: Command[]; loading: boolean } {
  const { ep } = useApp();
  const navigate = useNavigate();
  const routeId = useMatches().at(-1)?.routeId ?? "";
  const me = useMe().data;
  const tenants = useTenants().data ?? [];
  const operator = !!me?.operator;
  const installation = useInOperatorArea();
  const { tid, entry } = useNavTenant();
  const current = useCurrentTenant();
  const may = permissions(entry?.tenant_role ?? (operator ? "operator" : undefined), operator);
  // an organisation whose pages and records may be read: one's own and not pending deletion, or an operator's view
  const here = !installation && !!tid && !current.loading && (entry ? entry.status !== "pending_deletion" : operator);
  const page = usePageCommands();
  const ask = useAssistantOpener();
  const apps = useLauncher(tid, open && here);
  const search = useDebounced(typed);
  const wanted = search.length >= 2;
  const members = useQuery({
    queryKey: [...keys.members(tid), "palette", search],
    queryFn: () => ep.members(tid, { q: search, limit: "8" }).then((r) => r.items),
    enabled: open && here && wanted,
  });
  const workspaces = useQuery({ ...queries.workspaces(ep, tid), enabled: open && here && wanted });
  const collections = useCollections(tid, open && here && wanted && may.canManage);
  const agents = useQuery({ ...queries.agents(ep, tid), enabled: open && here && wanted && may.canManage });
  const admin = open && installation && wanted;
  const foundTenants = useQuery({
    queryKey: ["operator", "palette", "tenants", search],
    queryFn: () => ep.client.get<{ items: Tenant[] }>(`/admin/v1/tenants?${query({ q: search })}`).then((r) => r.items),
    enabled: admin,
  });
  const foundUsers = useQuery({
    queryKey: ["operator", "palette", "users", search],
    queryFn: () => ep.client.get<{ items: User[] }>(`/admin/v1/users?${query({ q: search, limit: "5" })}`).then((r) => r.items),
    enabled: admin,
  });

  const to = (path: string, params?: object, extra?: object) => () => void navigate({ to: path, params: params as never, ...(extra as object) });
  const commands: Command[] = [];

  const pages = installation ? OPERATOR_NAV.flatMap((g) => g.items) : here ? tenantNav(may.canView).flatMap((g) => g.items) : [];
  for (const p of pages) {
    const Icon = p.icon;
    commands.push({
      id: `page${p.to}`,
      group: t("Pages"),
      label: t(p.label),
      keywords: p.label, // the English name finds it in every language
      icon: <Icon aria-hidden />,
      keys: p.key ? ["g", p.key] : undefined,
      run: to(p.to, installation ? undefined : { tid }),
    });
  }
  commands.push(
    { id: "page/account", group: t("Pages"), label: t("My account"), icon: <UserRound aria-hidden />, run: to("/account") },
    { id: "page/organisations", group: t("Pages"), label: t("All organisations"), icon: <LayoutList aria-hidden />, run: to("/organisations") },
  );

  for (const c of page) commands.push({ id: `action-${c.id}`, group: t("Actions"), label: c.label, keywords: c.keywords, icon: <Zap aria-hidden />, run: c.run });
  if (here && may.canManage && !page.some((c) => c.label === "Invite people")) {
    commands.push({ id: "action-invite", group: t("Actions"), label: t("Invite people"), icon: <UserPlus aria-hidden />, run: to("/t/$tid/invitations", { tid }, { search: { invite: true } }) });
  }
  commands.push({ id: "action-shortcuts", group: t("Actions"), label: t("Keyboard shortcuts"), icon: <Keyboard aria-hidden />, keys: ["?"], run: onShortcuts });

  if (here) {
    for (const app of apps.data ?? []) {
      const href = launchHref(app);
      if (href) commands.push({ id: `app-${app.app}`, group: t("Apps"), label: t("Open {app}", { app: app.name }), icon: <ExternalLink aria-hidden />, run: () => location.assign(href) });
    }
  }
  if (here && wanted) {
    const hit = (name: string) => name.toLowerCase().includes(search.toLowerCase());
    for (const w of (workspaces.data ?? []).filter((w) => hit(w.name)).slice(0, 5)) {
      commands.push({ id: `workspace-${w.id}`, group: t("Workspaces"), label: w.name, matched: true, icon: <FolderKanban aria-hidden />, run: to("/t/$tid/workspaces", { tid }, { search: { q: w.name } }) });
    }
    for (const c of (collections.data ?? []).filter((c) => hit(c.name)).slice(0, 5)) {
      commands.push({ id: `collection-${c.id}`, group: t("Role collections"), label: c.name, matched: true, icon: <Layers aria-hidden />, run: to("/t/$tid/collections/$id", { tid, id: c.id }) });
    }
    for (const a of (agents.data ?? []).filter((a) => hit(a.name)).slice(0, 5)) {
      commands.push({ id: `agent-${a.id}`, group: t("Agents"), label: a.name, matched: true, icon: <Bot aria-hidden />, run: to("/t/$tid/agents", { tid }, { search: { q: a.name } }) });
    }
    for (const m of members.data ?? []) {
      const name = m.display_name || m.email || m.user_id.slice(0, 8);
      commands.push({
        id: `member-${m.user_id}`,
        group: t("Members"),
        label: name,
        matched: true,
        icon: <UserRound aria-hidden />,
        run: to("/t/$tid/members", { tid }, { search: { member: m.user_id } }),
      });
    }
  }
  if (admin) {
    for (const org of foundTenants.data?.slice(0, 5) ?? []) {
      commands.push({ id: `tenant-${org.id}`, group: t("Organisations of the installation"), label: org.name, matched: true, icon: <Building2 aria-hidden />, run: to("/operator/tenants/$tenantId", { tenantId: org.id }) });
    }
    for (const u of foundUsers.data?.slice(0, 5) ?? []) {
      commands.push({ id: `user-${u.id}`, group: t("Users"), label: u.display_name || u.email || u.id, matched: true, icon: <UserRound aria-hidden />, run: to("/operator/users/$userId", { userId: u.id }) });
    }
  }

  if (me?.operator || me?.operator_second_factor_required) {
    commands.push({ id: "switch-installation", group: t("Organisations"), label: t("Installation"), icon: <Server aria-hidden />, run: to("/operator") });
  }
  for (const org of tenants) {
    if (org.id === tid && !installation) continue;
    commands.push({
      id: `switch-${org.id}`,
      group: t("Organisations"),
      label: org.name,
      keywords: `${org.slug} switch organisation`,
      icon: <ArrowRight aria-hidden />,
      run: () => {
        rememberTenant(org.id);
        void navigate({ to: pageIn(org, routeId) as "/t/$tid", params: { tid: org.id } });
      },
    });
  }
  // last, so that it never comes before what the typing found; what was typed is carried into the question
  if (ask) {
    commands.push({
      id: "assistant",
      group: t("Assistant"),
      label: typed ? t("Ask the assistant: {question}", { question: typed }) : t("Ask the assistant"),
      keywords: "ai help question",
      matched: !!typed,
      icon: <Sparkles aria-hidden />,
      run: () => ask(typed),
    });
  }
  return { commands, loading: (admin && (foundTenants.isFetching || foundUsers.isFetching)) || (wanted && members.isFetching) };
}

/** The "?" dialog: what the keyboard does. */
export function ShortcutList({ open, onClose }: { open: boolean; onClose: () => void }) {
  const single = useSingleKeys();
  const assistant = useAssistantOpener();
  const rows: [string, string[]][] = [
    [t("Search or jump to"), [isMac() ? "⌘" : "Ctrl", "K"]],
    [t("Search or jump to"), ["/"]],
    [t("This list"), ["?"]],
    ...(assistant ? [[t("Ask the assistant"), [isMac() ? "⌘" : "Ctrl", "J"]] as [string, string[]]] : []),
    ...TENANT_NAV.flatMap((g) => g.items)
      .filter((i) => i.key)
      .map((i): [string, string[]] => [t("Go to {page}", { page: t(i.label) }), ["g", i.key!]]),
  ];
  return (
    <Dialog open={open} onClose={onClose} title={t("Keyboard shortcuts")} description={single ? undefined : t("Single-key shortcuts are off. Turn them on in your user menu.")}>
      <dl className="flex flex-col gap-1.5">
        {rows.map(([what, keys]) => (
          <div key={`${what}${keys.join()}`} className="flex items-center justify-between gap-4">
            <dt className="text-body text-fg">{what}</dt>
            <dd className="flex gap-1">
              {keys.map((k) => (
                <Kbd key={k}>{k}</Kbd>
              ))}
            </dd>
          </div>
        ))}
      </dl>
    </Dialog>
  );
}
