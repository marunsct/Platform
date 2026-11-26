// SPDX-License-Identifier: Apache-2.0
import { useState } from "react";
import { useMutation } from "@tanstack/react-query";
import { BadgeCheck, Download } from "lucide-react";
import { AdminPage } from "../app/AdminPage";
import { AuditLog, useAuditFilter, useVerify } from "../app/AuditLog";
import { useApp } from "../app/context";
import { keys, useCurrentTenant } from "../app/queries";
import { PageHeader, errorText } from "../app/states";
import { Button, useToast } from "../ui";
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
  const [view, setView] = useState<"events" | "destinations">("events");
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
  return (
    <>
      <PageHeader
        title="Audit log"
        description="Every change to members, roles, agents and security settings, in a tamper-evident chain."
        actions={
          <>
            <Button
              icon={<Download className="size-3.5" />}
              loading={download.isPending}
              onClick={() => download.mutate()}
              title="Every event of the chosen days (all of them without dates), one JSON object per line. The actor and action filters do not apply."
            >
              Export
            </Button>
            <Button icon={<BadgeCheck className="size-3.5" />} loading={verify.isPending} onClick={() => verify.mutate()}>
              Verify chain
            </Button>
          </>
        }
      />
      <div role="group" aria-label="Show" className="mb-4 flex gap-1">
        {(["events", "destinations"] as const).map((v) => (
          <Button key={v} size="sm" variant={view === v ? "secondary" : "ghost"} aria-pressed={view === v} onClick={() => setView(v)}>
            {v === "events" ? "Events" : "Streaming destinations"}
          </Button>
        ))}
      </div>
      {view === "events" ? <AuditLog filter={filter} queryKey={keys.audit(tid)} load={(q) => ep.audit(tid, q)} /> : <AuditSinks tid={tid} />}
    </>
  );
}
