// SPDX-License-Identifier: Apache-2.0
// Connected programs: outside MCP clients, such as an AI assistant, that people let act for them
// (docs/guide/mcp-clients.md). The person's own on My account; with an organisation, its members' on Agents. A program is
// connected in its own sign-in, so without any there is nothing to show. Loaded when shown.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useApp } from "../../app/context";
import { ErrorState, errorText, formatDate, relative } from "../../app/states";
import { ApiError } from "../../lib/api";
import { t } from "../../i18n";
import { ConfirmDialog, DataTable, Section, useToast, type Column } from "../../ui";

interface ClientConsent {
  id: string;
  client_id: string;
  client_name: string;
  client_host: string;
  tenant_name: string;
  user_name: string;
  app_name: string;
  permissions: string[];
  expires_at: string;
  last_used_at: string | null;
}

export function Clients({ tid }: { tid?: string }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const at = `/v1/${tid ? `tenants/${encodeURIComponent(tid)}` : "me"}/client-consents`;
  const key = tid ? ["tenant", tid, "client-consents"] : ["me", "client-consents"];
  // the most a page holds: an organisation with more connections than that ends the newest first
  const list = useQuery({ queryKey: key, queryFn: () => ep.client.get<{ items: ClientConsent[] }>(tid ? `${at}?limit=1000` : at).then((r) => r.items) });
  const [asked, setAsked] = useState<ClientConsent | null>(null);
  const end = useMutation({
    mutationFn: (c: ClientConsent) => ep.client.del(`${at}/${encodeURIComponent(c.id)}`),
    onSuccess: (_r, c) => {
      setAsked(null);
      toast.success(t("{provider} disconnected", { provider: c.client_name }));
    },
    onSettled: () => void qc.invalidateQueries({ queryKey: key }),
  });
  // a server older than this list answers 404
  if (list.error && !(list.error instanceof ApiError && list.error.status === 404)) {
    return (
      <Section title={t("Connected programs")}>
        <ErrorState error={list.error} onRetry={() => void list.refetch()} />
      </Section>
    );
  }
  if (!list.data?.length) return null;
  const columns: Column<ClientConsent>[] = [
    {
      id: "program",
      header: t("Program"),
      priority: 1,
      cell: (c) => (
        <div className="min-w-0 py-1">
          <div className="font-medium break-words text-fg">{c.client_name}</div>
          <div className="text-small break-all text-fg-muted" title={c.client_id}>
            {t("from {host}", { host: c.client_host })}
          </div>
        </div>
      ),
    },
    tid ? { id: "person", header: t("For"), cell: (c) => c.user_name } : { id: "organisation", header: t("Organisation"), cell: (c) => c.tenant_name },
    { id: "app", header: t("App"), cell: (c) => c.app_name },
    { id: "may", header: t("May do"), cell: (c) => <span className="text-small break-words">{c.permissions.join(", ")}</span> },
    { id: "until", header: t("Until"), cell: (c) => formatDate(c.expires_at) },
    { id: "used", header: t("Last used"), className: "text-fg-muted", cell: (c) => (c.last_used_at ? relative(c.last_used_at) : t("never")) },
  ];
  return (
    <Section
      title={t("Connected programs")}
      description={tid ? t("Outside programs, such as AI assistants, that members let use an app for them.") : t("Outside programs, such as AI assistants, that you let use an app for you.")}
    >
      <DataTable
        label={t("Connected programs")}
        columns={columns}
        rows={list.data}
        rowKey={(c) => c.id}
        rowName={(c) => c.client_name}
        actions={(c) => [
          {
            label: t("Disconnect"),
            danger: true,
            onSelect: () => {
              end.reset();
              setAsked(c);
            },
          },
        ]}
      />
      <ConfirmDialog
        open={asked !== null}
        onClose={() => setAsked(null)}
        onConfirm={() => asked && end.mutate(asked)}
        loading={end.isPending}
        danger
        title={t("Disconnect {provider}?", { provider: asked?.client_name ?? "" })}
        description={
          tid
            ? t("It can no longer use {app} for {name}. To connect it again, they sign in from the program.", { app: asked?.app_name ?? t("the app"), name: asked?.user_name ?? "" })
            : t("It can no longer use {app} for you. To connect it again, you sign in from the program.", { app: asked?.app_name ?? t("the app") })
        }
        confirmLabel={t("Disconnect")}
        error={end.error && errorText(end.error)}
      />
    </Section>
  );
}
