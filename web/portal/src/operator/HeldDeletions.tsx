// SPDX-License-Identifier: Apache-2.0
// The deletions that are held (ADR 0012 sections 5.2 and 21). Either an app said it deleted an organisation's data and
// Matura's count disagrees or could not be made, or Matura deletes the data itself (delete.by: matura) and a turn of
// its deletion stopped. The binding stays retiring until the cause is gone (Matura tries again), the app deletes the
// rest, or an operator gives their word on purpose. The word is given in the table of the organisation below, where
// the override dialog is.
import { useInfiniteQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ShieldAlert } from "lucide-react";
import { ErrorState, relative } from "../app/states";
import { checkSentence } from "../lib/bindings";
import { Badge, DataTable, EmptyState, InfiniteList, Section, TableSkeleton, type Column } from "../ui";
import { operatorKeys, useOperatorApi, type DataRun } from "./api";

// What a stopped turn of Matura's own deletion found, in a sentence. The reason is the line under "Who must act" in the
// organisation's table below.
function deletionSentence(r: DataRun): string {
  const rows = `${r.remaining} row${r.remaining === 1 ? "" : "s"}`;
  switch (r.result) {
    case "rows_remain":
      return `Matura deleted, and ${rows} remain.`;
    case "unproven":
      return "Matura deleted and counts nothing, but nothing showed that its login sees the rows, so this proves nothing.";
    case "incomplete":
      return "Matura deleted and counts nothing, but the app's data map does not cover every table, so this proves nothing.";
  }
  return "A turn of Matura's own deletion stopped before the data was gone. The organisation's table below says why.";
}

export default function HeldDeletions() {
  const api = useOperatorApi();
  const list = useInfiniteQuery({
    queryKey: operatorKeys.heldRuns,
    initialPageParam: "",
    queryFn: ({ pageParam }) => api.dataRuns({ held: true, cursor: pageParam }),
    getNextPageParam: (p) => p.next_cursor || undefined,
  });
  const cols: Column<DataRun>[] = [
    {
      id: "org",
      header: "Organisation",
      priority: 1,
      cell: (r) =>
        r.tenant_id ? (
          <Link to="/operator/tenants/$tenantId" params={{ tenantId: r.tenant_id }} className="font-mono text-accent-text hover:underline">
            {r.tenant_id.slice(0, 8)}
          </Link>
        ) : (
          "—"
        ),
    },
    {
      id: "app",
      header: "App and service",
      cell: (r) => (
        <span className="py-1">
          <span className="font-medium text-fg">{r.app}</span> <span className="text-fg-muted">{r.service}</span>
        </span>
      ),
    },
    {
      id: "result",
      header: "What Matura found",
      cell: (r) => (
        <div className="max-w-sm py-1 text-small break-words">
          <Badge tone="danger">{(r.result ?? r.state).replace("_", " ")}</Badge>
          <div className="mt-1 text-fg-muted">
            {r.kind === "delete" ? deletionSentence(r) : checkSentence({ run_id: r.id, kind: r.kind === "vouch" ? "vouch" : "check", result: r.result ?? "", runner: r.runner, finished_at: r.finished_at, counted: r.counted, kept: r.kept, remaining: r.remaining, tables_with_rows: 0 })}
          </div>
        </div>
      ),
    },
    { id: "when", header: "When", className: "text-fg-muted", cell: (r) => (r.finished_at ? relative(r.finished_at) : "—") },
  ];
  return (
    <Section title="Held by Matura's count" label="Deletions held by Matura's count" description="Either the app said it deleted the data and Matura's count disagrees or could not be made, or Matura deletes the data itself and its deletion stopped. A deletion stays open until its cause is fixed (Matura tries again by itself), the app deletes the rest, or you confirm it on purpose below.">
      <InfiniteList
        query={list}
        items={(d) => d.pages.flatMap((p) => p.items)}
        skeleton={<TableSkeleton columns={cols.map((c) => c.header)} rows={2} />}
        renderError={(error, retry) => <ErrorState error={error} onRetry={retry} />}
        empty={<EmptyState icon={<ShieldAlert />} title="No deletion is held" />}
      >
        {(rows) => <DataTable label="Held deletions" rows={rows} rowKey={(r) => r.id} columns={cols} />}
      </InfiniteList>
    </Section>
  );
}
