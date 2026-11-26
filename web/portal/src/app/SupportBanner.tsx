// SPDX-License-Identifier: Apache-2.0
import { Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { useApp } from "./context";
import { keys } from "./queries";
import { spoken, useSupportDecision } from "./support";
import { Button } from "../ui";

/**
 * Above every page of an organisation while an operator's request waits for an answer: owners answer it there,
 * admins see it. A failure to look is left silent; the Settings page shows it.
 */
export function SupportBanner({ tid, owner }: { tid: string; owner: boolean }) {
  const { ep } = useApp();
  const requests = useQuery({ queryKey: keys.supportAccess(tid), queryFn: () => ep.supportAccess(tid), refetchInterval: 60_000 });
  const decide = useSupportDecision(tid);
  return (
    <>
      {requests.data
        ?.filter((a) => a.state === "pending")
        .map((a) => (
          <div
            key={a.id}
            role="region"
            aria-label="Support access request"
            className="mb-6 flex flex-wrap items-center justify-between gap-3 rounded-md border border-border-strong bg-warning-subtle px-3 py-2 text-[13px] text-fg"
          >
            <div className="min-w-0">
              <p className="break-words">
                <strong className="font-medium">{a.operator_email ?? "An operator"}</strong> asks for read-only support access for{" "}
                {spoken(a.duration_minutes)}.
              </p>
              <p className="text-xs break-words text-fg-muted">Reason: {a.reason}</p>
            </div>
            <div className="flex items-center gap-2">
              <Link to="/t/$tid/settings" params={{ tid }} className="text-accent hover:underline">
                {owner ? "All requests" : "Only an owner can answer"}
              </Link>
              {owner ? (
                <>
                  <Button size="sm" disabled={decide.isPending} onClick={() => decide.mutate({ id: a.id, action: "deny" })}>
                    Deny
                  </Button>
                  <Button size="sm" variant="primary" disabled={decide.isPending} onClick={() => decide.mutate({ id: a.id, action: "approve" })}>
                    Approve
                  </Button>
                </>
              ) : null}
            </div>
          </div>
        ))}
    </>
  );
}
