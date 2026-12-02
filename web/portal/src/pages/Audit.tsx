// SPDX-License-Identifier: Apache-2.0
import { useMutation } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import { BadgeCheck, Download } from "lucide-react";
import { AdminPage } from "../app/AdminPage";
import { AuditLog, useAuditFilter, useVerify } from "../app/AuditLog";
import { useCommand } from "../app/commands";
import { useApp } from "../app/context";
import { keys, useCurrentTenant } from "../app/queries";
import { PageHeader, errorText } from "../app/states";
import { Button, Tabs, Tooltip, useToast } from "../ui";
import { AuditSinks } from "./AuditSinks";

export function AuditPage() {
  return (
    <AdminPage title="Audit log" what="read the audit log">
      <AuditContent />
    </AdminPage>
  );
}

/** Hands the browser a file the portal fetched: the request needs the sign-in's header, so a plain link would not do. */
function save(file: Blob, name: string) {
  const url = URL.createObjectURL(file);
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 60_000);
}

function AuditContent() {
  const { ep } = useApp();
  const { tid, entry } = useCurrentTenant();
  const toast = useToast();
  const search = useSearch({ strict: false }) as { view?: string };
  const view = search.view === "destinations" ? "destinations" : "events";
  const navigate = useNavigate();
  const setView = (to: "events" | "destinations") => {
    const change = (now: Record<string, unknown>) => ({ ...now, view: to === "events" ? undefined : to });
    void navigate({ search: change, replace: true, resetScroll: false } as never);
  };
  const filter = useAuditFilter();
  const verify = useVerify(() => ep.verifyAudit(tid));
  const download = useMutation({
    mutationFn: () => ep.exportAudit(tid, filter.range),
    onSuccess: (file) => {
      const days = [filter.fromDay && `from-${filter.fromDay}`, filter.toDay && `to-${filter.toDay}`].filter(Boolean);
      save(file, `${["audit", entry?.slug ?? tid, ...days].join("-")}.ndjson`);
    },
    onError: (e) => toast.error("Couldn't export", errorText(e)),
  });
  useCommand({ id: "audit.verify", label: "Verify chain", run: () => verify.mutate() });
  return (
    <>
      <PageHeader
        title="Audit log"
        description="Every change to members, roles, agents and security settings, in a tamper-evident chain."
        actions={
          <>
            <Tooltip label="Every event of the chosen days (all of them without dates), one JSON object per line. The other filters do not apply." placement="bottom">
              <Button icon={<Download aria-hidden className="size-3.5" />} loading={download.isPending} onClick={() => download.mutate()}>
                Export
              </Button>
            </Tooltip>
            <Button icon={<BadgeCheck className="size-3.5" />} loading={verify.isPending} onClick={() => verify.mutate()}>
              Verify chain
            </Button>
          </>
        }
      />
      <Tabs
        label="Show"
        tabs={[
          { id: "events", label: "Events" },
          { id: "destinations", label: "Streaming destinations" },
        ]}
        value={view}
        onChange={setView}
      >
        {view === "events" ? <AuditLog filter={filter} queryKey={keys.audit(tid)} load={(q) => ep.audit(tid, q)} /> : <AuditSinks tid={tid} />}
      </Tabs>
    </>
  );
}
