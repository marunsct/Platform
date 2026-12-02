// SPDX-License-Identifier: Apache-2.0
// The one thing operators do to a tenant's security policy: lift an IP allow-list that locked its people out.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useApp } from "../app/context";
import { keys } from "../app/queries";
import { QueryView, errorText } from "../app/states";
import type { SecurityPolicy } from "../lib/types";
import { Button, Card, ConfirmDialog, Section, useToast } from "../ui";
import { auditChanged } from "./api";

export function TenantSecurity({ tid }: { tid: string }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [asking, setAsking] = useState(false);
  const policy = useQuery({ queryKey: keys.securityPolicy(tid), queryFn: () => ep.securityPolicy(tid) });
  const lift = useMutation({
    // the rest of the policy is the tenant's: it is sent back as it was read, and refused if it changed since
    mutationFn: (p: SecurityPolicy) =>
      ep.putSecurityPolicy(
        tid,
        { require_mfa: p.require_mfa, session_max_age: p.session_max_age, idle_timeout: p.idle_timeout, allowed_email_domains: p.allowed_email_domains, ip_allowlist: [] },
        p.version,
      ),
    onSuccess: (after) => {
      qc.setQueryData(keys.securityPolicy(tid), after);
      void auditChanged(qc);
      toast.success("IP allow-list lifted");
    },
    onError: (e) => {
      toast.error("Couldn't lift the allow-list", errorText(e));
      void qc.invalidateQueries({ queryKey: keys.securityPolicy(tid) });
    },
    onSettled: () => setAsking(false),
  });
  return (
    <Section title="IP allow-list" label="IP allow-list">
      <QueryView query={policy} rows={1}>
        {(p) => (
          <Card className="flex flex-wrap items-center justify-between gap-3 p-4">
            {p.ip_allowlist.length === 0 ? (
              <p className="text-body text-fg-muted">None: its members may connect from any address.</p>
            ) : (
              <>
                <div className="min-w-0">
                  <p className="text-body text-fg-muted">Its members may connect only from:</p>
                  <p className="font-mono text-small break-words text-fg">{p.ip_allowlist.join(", ")}</p>
                </div>
                <Button onClick={() => setAsking(true)}>Lift IP allow-list</Button>
              </>
            )}
          </Card>
        )}
      </QueryView>
      <ConfirmDialog
        open={asking}
        onClose={() => setAsking(false)}
        onConfirm={() => policy.data && lift.mutate(policy.data)}
        loading={lift.isPending}
        danger
        title="Lift the IP allow-list?"
        description="Do this when the organisation locked itself out. Its members can then connect from any address until an owner or admin sets a new list. The rest of its security policy stays."
        confirmLabel="Lift it"
      />
    </Section>
  );
}
