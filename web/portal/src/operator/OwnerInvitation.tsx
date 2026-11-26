// SPDX-License-Identifier: Apache-2.0
// A tenant an operator created, until its owner accepts: the invitation, sent again or to another address. It is the
// only invitation of any tenant an operator sees.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Send } from "lucide-react";
import { keys } from "../app/queries";
import { Card, QueryView, errorText, formatDate } from "../app/states";
import type { Invitation, Tenant } from "../lib/types";
import { LinkDialog, StateBadge } from "../pages/Invitations";
import { Button, Dialog, Field, Input, useToast } from "../ui";
import { operatorKeys, useOperatorApi } from "./api";

export function OwnerInvitation({ tenant: t }: { tenant: Tenant }) {
  const api = useOperatorApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [changing, setChanging] = useState(false);
  const [email, setEmail] = useState("");
  const [sent, setSent] = useState<Invitation | null>(null);
  const invitation = useQuery({ queryKey: operatorKeys.ownerInvitation(t.id), queryFn: () => api.ownerInvitation(t.id) });
  const send = useMutation({
    mutationFn: (to: string) => api.sendOwnerInvitation(t.id, to),
    onSuccess: (inv) => {
      setChanging(false);
      setSent(inv);
    },
    onError: (e, to) => {
      if (!to) toast.error("Couldn't send the invitation", errorText(e));
    },
    // also after a refusal: the owner may have accepted meanwhile
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: operatorKeys.ownerInvitation(t.id) });
      void qc.invalidateQueries({ queryKey: keys.tenant(t.id) });
    },
  });
  const active = t.status === "active";
  const valid = /^[^\s@]+@[^\s@]+$/.test(email.trim());
  return (
    <section aria-label="Owner invitation" className="mt-8">
      <h2 className="mb-3 text-sm font-semibold text-fg">Waiting for its owner</h2>
      <QueryView query={invitation} rows={1}>
        {(inv) => (
          <Card className="flex flex-wrap items-center gap-3 p-4">
            <div className="min-w-0 flex-1">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-medium break-all text-fg">{inv.email}</span>
                <StateBadge state={inv.state} />
              </div>
              <p className="mt-1 text-xs text-fg-muted">
                Invited {formatDate(inv.created_at)}
                {inv.state === "pending" ? `, until ${formatDate(inv.expires_at)}` : ""}. The organisation has no member until this is accepted.
                {active ? "" : " It can be sent while the tenant is active."}
              </p>
            </div>
            {active ? (
              <div className="flex gap-2">
                <Button
                  onClick={() => {
                    send.reset();
                    setEmail("");
                    setChanging(true);
                  }}
                >
                  Change address
                </Button>
                <Button icon={<Send className="size-3.5" />} loading={send.isPending && !changing} onClick={() => send.mutate("")}>
                  Resend
                </Button>
              </div>
            ) : null}
          </Card>
        )}
      </QueryView>
      <Dialog
        open={changing}
        onClose={() => setChanging(false)}
        title="Invite another owner"
        description="The invitation goes to this address instead, and earlier links stop working."
        onSubmit={() => valid && send.mutate(email.trim())}
        footer={
          <>
            <Button onClick={() => setChanging(false)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={send.isPending} disabled={!valid}>
              Send invitation
            </Button>
          </>
        }
      >
        <Field label="Owner's email" error={changing && send.error ? errorText(send.error) : undefined}>
          {(id) => <Input id={id} type="email" autoComplete="off" autoFocus value={email} onChange={(e) => setEmail(e.target.value)} />}
        </Field>
      </Dialog>
      <LinkDialog inv={sent} onClose={() => setSent(null)} />
    </section>
  );
}
