// SPDX-License-Identifier: Apache-2.0
// Connected programs: outside MCP clients, such as an AI assistant, that people let act for them
// (docs/guide/mcp-clients.md). The person's own on My account; with an organisation, its members' on Agents. A program is
// connected in its own sign-in, so without any there is nothing to show. Loaded when shown.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useApp } from "../../app/context";
import { ErrorState, errorText, formatDate, relative } from "../../app/states";
import { ApiError } from "../../lib/api";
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
      toast.success(`${c.client_name} disconnected`);
    },
    onSettled: () => void qc.invalidateQueries({ queryKey: key }),
  });
  // a server older than this list answers 404
  if (list.error && !(list.error instanceof ApiError && list.error.status === 404)) {
    return (
      <Section title="Connected programs">
        <ErrorState error={list.error} onRetry={() => void list.refetch()} />
      </Section>
    );
  }
  if (!list.data?.length) return null;
  const columns: Column<ClientConsent>[] = [
    {
      id: "program",
      header: "Program",
      priority: 1,
      cell: (c) => (
        <div className="min-w-0 py-1">
          <div className="font-medium break-words text-fg">{c.client_name}</div>
          <div className="text-small break-all text-fg-muted" title={c.client_id}>
            from {c.client_host}
          </div>
        </div>
      ),
    },
    tid ? { id: "person", header: "For", cell: (c) => c.user_name } : { id: "organisation", header: "Organisation", cell: (c) => c.tenant_name },
    { id: "app", header: "App", cell: (c) => c.app_name },
    { id: "may", header: "May do", cell: (c) => <span className="text-small break-words">{c.permissions.join(", ")}</span> },
    { id: "until", header: "Until", cell: (c) => formatDate(c.expires_at) },
    { id: "used", header: "Last used", className: "text-fg-muted", cell: (c) => (c.last_used_at ? relative(c.last_used_at) : "never") },
  ];
  return (
    <Section
      title="Connected programs"
      description={tid ? "Outside programs, such as AI assistants, that members let use an app for them." : "Outside programs, such as AI assistants, that you let use an app for you."}
    >
      <DataTable
        label="Connected programs"
        columns={columns}
        rows={list.data}
        rowKey={(c) => c.id}
        rowName={(c) => c.client_name}
        actions={(c) => [
          {
            label: "Disconnect",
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
        title={`Disconnect ${asked?.client_name ?? ""}?`}
        description={`It can no longer use ${asked?.app_name ?? "the app"} for ${tid ? asked?.user_name : "you"}. To connect it again, ${tid ? "they" : "you"} sign in from the program.`}
        confirmLabel="Disconnect"
        error={end.error && errorText(end.error)}
      />
    </Section>
  );
}
