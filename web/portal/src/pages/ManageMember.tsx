// SPDX-License-Identifier: Apache-2.0
// What owners and admins do with one member beyond their role: deactivate, and, for the accounts the organisation
// governs (spec §16.3), see their sessions, sign them out and reset their second factors.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient, type UseQueryResult } from "@tanstack/react-query";
import { useApp } from "../app/context";
import { useMemberAccess } from "../app/MemberAccess";
import { optimisticList } from "../app/optimistic";
import { keys } from "../app/queries";
import { errorText, formatDateTime } from "../app/states";
import type { Member, Session } from "../lib/types";
import { Button, ConfirmDialog, Dialog, Spinner, useToast } from "../ui";
import { memberName } from "./Members";

type Action = "deactivate" | "reactivate" | "sign-out" | "reset-mfa";

const ask: Record<Exclude<Action, "reactivate">, { title: (name: string) => string; text: string; label: string }> = {
  deactivate: {
    title: (n) => `Deactivate ${n}?`,
    text: "They stay a member, with their role and app roles, but lose access to this organisation at once until you reactivate them. They still count against the plan's member limit.",
    label: "Deactivate",
  },
  "sign-out": {
    title: (n) => `Sign ${n} out everywhere?`,
    text: "Every session of their account ends, also the ones for other organisations. They can sign in again.",
    label: "Sign them out",
  },
  "reset-mfa": {
    title: (n) => `Reset ${n}'s second factors?`,
    text: "Their authenticator app, security keys, passkeys and recovery codes are removed, and they are signed out. Where a second factor is required they set up a new one at the next sign-in.",
    label: "Reset",
  },
};

/** What to say when an action is refused: named for the action, as its button is. */
const failed: Record<Action, (name: string) => string> = {
  deactivate: (n) => `Couldn't deactivate ${n}`,
  reactivate: (n) => `Couldn't reactivate ${n}`,
  "sign-out": (n) => `Couldn't sign ${n} out`,
  "reset-mfa": (n) => `Couldn't reset ${n}'s second factors`,
};

function Sessions({ sessions }: { sessions: UseQueryResult<Session[]> }) {
  if (sessions.isPending) return <Spinner className="size-4" />;
  if (sessions.isError) return <p className="text-small text-fg-muted">{errorText(sessions.error)}</p>;
  if (sessions.data.length === 0) return <p className="text-small text-fg-muted">Not signed in anywhere.</p>;
  return (
    <ul className="flex max-h-48 flex-col gap-2 overflow-y-auto">
      {sessions.data.map((s) => (
        <li key={s.id} className="rounded-md border border-border px-3 py-2 text-small">
          <div className="font-medium text-fg">
            {s.ip_address}
            {s.clients?.length ? <span className="font-normal text-fg-muted"> · {s.clients.join(", ")}</span> : null}
          </div>
          <div className="text-fg-muted">
            Started {formatDateTime(s.started_at)}, last used {formatDateTime(s.last_access_at)}
          </div>
        </li>
      ))}
    </ul>
  );
}

function Body({ tid, member: m, onClose }: { tid: string; member: Member; onClose: () => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [asking, setAsking] = useState<Exclude<Action, "reactivate"> | null>(null);
  const name = memberName(m);
  const active = m.status === "active";
  const act = useMutation({
    mutationFn: async (a: Action): Promise<string> => {
      switch (a) {
        case "deactivate":
          await ep.setMemberStatus(tid, m.user_id, "deactivated");
          return `${name} is deactivated`;
        case "reactivate":
          await ep.setMemberStatus(tid, m.user_id, "active");
          return `${name} is active again`;
        case "sign-out":
          await ep.signOutMember(tid, m.user_id);
          return `${name} was signed out`;
        case "reset-mfa": {
          const { removed } = await ep.resetMemberMFA(tid, m.user_id);
          return removed ? `${name}'s second factors were removed` : `${name} had no second factor`;
        }
      }
    },
    // the status shows at once; signing out and resetting wait for the server
    onMutate: async (a) => {
      if (a !== "deactivate" && a !== "reactivate") return undefined;
      setAsking(null);
      const status = a === "deactivate" ? "deactivated" : "active";
      return optimisticList<Member>(qc, keys.members(tid), { update: (x) => (x.user_id === m.user_id ? { ...x, status } : x) });
    },
    onSuccess: (done) => toast.success(done),
    onError: (e, a, rollback) => {
      rollback?.();
      toast.error(failed[a](name), errorText(e));
    },
    onSettled: (_done, _error, a) => {
      setAsking(null);
      // exact: the sessions are under this key, and a deactivated member's must not be asked for again
      void qc.invalidateQueries({ queryKey: keys.members(tid), exact: true });
      if (a !== "deactivate") void qc.invalidateQueries({ queryKey: keys.memberSessions(tid, m.user_id) });
    },
  });
  const changing = act.isPending && (act.variables === "deactivate" || act.variables === "reactivate");
  // the server answers only for active members whose account the organisation governs, and the same rule decides
  // signing them out and resetting their second factors: both are offered once the sessions were read. While the
  // status is changing the server may still refuse, so they are not asked for yet.
  // a deactivation that has succeeded may be known here before the member's new status is
  const sessions = useQuery({
    queryKey: keys.memberSessions(tid, m.user_id),
    queryFn: () => ep.memberSessions(tid, m.user_id),
    enabled: active && !changing && !(act.isSuccess && act.variables === "deactivate"),
  });
  const access = useMemberAccess(tid, m, name, active);
  return (
    <>
      <Dialog variant="sheet" open onClose={onClose} title={`Manage ${name}`} description={m.email ?? undefined} footer={<Button onClick={onClose}>Done</Button>}>
        <div className="flex items-center justify-between gap-3">
          <p className="text-body text-fg-muted">{active ? "Active in this organisation." : "Deactivated: no access to this organisation."}</p>
          {active ? (
            <Button size="sm" variant="danger-ghost" disabled={changing} onClick={() => setAsking("deactivate")}>
              Deactivate
            </Button>
          ) : (
            <Button size="sm" variant="primary" loading={changing} onClick={() => act.mutate("reactivate")}>
              Reactivate
            </Button>
          )}
        </div>
        {access.section}
        {active ? (
          <section aria-label="Sessions" className="flex flex-col gap-2">
            <h3 className="text-small font-semibold text-fg">Sessions</h3>
            <Sessions sessions={sessions} />
            {sessions.isSuccess ? (
              <div className="flex flex-wrap gap-2">
                <Button size="sm" onClick={() => setAsking("sign-out")}>
                  Sign out everywhere
                </Button>
                <Button size="sm" onClick={() => setAsking("reset-mfa")}>
                  Reset second factors
                </Button>
              </div>
            ) : null}
          </section>
        ) : null}
      </Dialog>
      {access.dialogs}
      <ConfirmDialog
        open={asking !== null}
        onClose={() => setAsking(null)}
        onConfirm={() => asking && act.mutate(asking)}
        loading={act.isPending}
        danger
        title={asking ? ask[asking].title(name) : ""}
        description={asking ? ask[asking].text : ""}
        confirmLabel={asking ? ask[asking].label : ""}
      />
    </>
  );
}

export function ManageMember({ tid, member, onClose }: { tid: string; member: Member | null; onClose: () => void }) {
  return member ? <Body key={member.user_id} tid={tid} member={member} onClose={onClose} /> : null;
}
