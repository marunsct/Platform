// SPDX-License-Identifier: Apache-2.0
import { Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { useApp } from "./context";
import { queries } from "./queries";
import { spoken, useSupportDecision } from "./support";
import { Banner, Button } from "../ui";

/**
 * Above every page of an organisation while an operator's request waits for an answer: owners answer it there,
 * admins see it. A failure to look is left silent; the Settings page shows it.
 */
export function SupportBanner({ tid, owner }: { tid: string; owner: boolean }) {
  const { ep } = useApp();
  const requests = useQuery({ ...queries.supportAccess(ep, tid), refetchInterval: 60_000 });
  const decide = useSupportDecision(tid);
  return (
    <>
      {requests.data
        ?.filter((a) => a.state === "pending")
        .map((a) => (
          <Banner
            key={a.id}
            tone="warning"
            label="Support access request"
            actions={
              <>
                <Link to="/t/$tid/settings" params={{ tid }} className="text-accent-text underline">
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
              </>
            }
          >
            <p className="break-words">
              <strong className="font-medium">{a.operator_email ?? "An operator"}</strong> asks for read-only support access for{" "}
              {spoken(a.duration_minutes)}.
            </p>
            <p className="text-small break-words">Reason: {a.reason}</p>
          </Banner>
        ))}
    </>
  );
}
