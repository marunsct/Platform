// SPDX-License-Identifier: Apache-2.0
// Inviting someone, and the link of an invitation: used by Invitations, Members and the operator's owner invitation.
import { useState } from "react";
import { useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { useApp } from "../app/context";
import { keys, queries, useCurrentTenant } from "../app/queries";
import { errorText } from "../app/states";
import { TENANT_ROLES, type Invitation, type InvitedRole, type TenantRole } from "../lib/types";
import { Button, CopyField, Dialog, Field, FormDialog, Input, Select } from "../ui";

/** The apps enabled in the organisation, each with its roles. */
function useEnabledAppRoles(tid: string, enabled: boolean) {
  const { ep } = useApp();
  const tenantApps = useQuery({ ...queries.tenantApps(ep, tid), enabled });
  const apps = useQuery({ ...queries.apps(ep), enabled });
  const slugs = (tenantApps.data ?? []).filter((a) => a.status === "enabled").map((a) => a.app);
  const roles = useQueries({ queries: slugs.map((s) => ({ queryKey: keys.roles(s), queryFn: () => ep.roles(s), staleTime: 60_000 })) });
  return slugs.map((slug, i) => ({
    slug,
    name: apps.data?.find((a) => a.slug === slug)?.name ?? slug,
    roles: roles[i]?.data ?? [],
  }));
}

export function InviteDialog({ open, onClose, onSent }: { open: boolean; onClose: () => void; onSent: (inv: Invitation) => void }) {
  const { ep } = useApp();
  const { tid, isOwner } = useCurrentTenant();
  const qc = useQueryClient();
  const [email, setEmail] = useState("");
  const [role, setRole] = useState<TenantRole>("member");
  const [appRoles, setAppRoles] = useState<Record<string, string>>({});
  const [error, setError] = useState("");
  const apps = useEnabledAppRoles(tid, open);
  const invite = useMutation({
    mutationFn: () => {
      const app_roles: InvitedRole[] = Object.entries(appRoles)
        .filter(([, r]) => r)
        .map(([app, r]) => ({ app, role: r }));
      return ep.invite(tid, { email: email.trim(), tenant_role: role, app_roles });
    },
    onSuccess: (inv) => {
      void qc.invalidateQueries({ queryKey: keys.invitations(tid) });
      setEmail("");
      setAppRoles({});
      setRole("member");
      onSent(inv);
    },
    onError: (e) => {
      void qc.invalidateQueries({ queryKey: keys.invitations(tid) }); // it may have been sent though the reply was lost
      setError(errorText(e));
    },
  });
  return (
    <FormDialog
      open={open}
      onClose={onClose}
      title="Invite someone"
      description="They get an email with a link to join. They sign in, or create an account, with this address."
      submitLabel="Send invitation"
      loading={invite.isPending}
      error={error || undefined}
      fields={{ email: /email|address/i }}
      onSubmit={() => {
        setError("");
        if (!/^[^\s@]+@[^\s@]+$/.test(email.trim())) return setError("Enter an email address.");
        invite.mutate();
      }}
    >
      {(errors) => (
        <>
          <Field label="Email" error={errors.email}>
            {(id) => <Input id={id} type="email" autoComplete="off" autoFocus placeholder="name@company.com" value={email} onChange={(e) => setEmail(e.target.value)} />}
          </Field>
          <Field label="Organisation role" hint="Owners and admins manage members, invitations and apps.">
            {(id) => (
              <Select id={id} value={role} onChange={(e) => setRole(e.target.value as TenantRole)}>
                {TENANT_ROLES.map((r) => (
                  <option key={r} value={r} disabled={r === "owner" && !isOwner}>
                    {r}
                  </option>
                ))}
              </Select>
            )}
          </Field>
          {apps.length > 0 ? (
            <fieldset className="flex flex-col gap-2">
              <legend className="mb-2 text-small font-medium text-fg">App roles</legend>
              {apps.map((a) => (
                <div key={a.slug} className="grid grid-cols-[1fr_1.3fr] items-center gap-3">
                  <span className="truncate text-body text-fg-muted">{a.name}</span>
                  <Select aria-label={`Role in ${a.name}`} value={appRoles[a.slug] ?? ""} onChange={(e) => setAppRoles({ ...appRoles, [a.slug]: e.target.value })}>
                    <option value="">Default role{a.roles.find((r) => r.is_default) ? ` (${a.roles.find((r) => r.is_default)!.name})` : ""}</option>
                    {a.roles.map((r) => (
                      <option key={r.name} value={r.name}>
                        {r.name}
                      </option>
                    ))}
                  </Select>
                </div>
              ))}
            </fieldset>
          ) : null}
        </>
      )}
    </FormDialog>
  );
}

export function LinkDialog({ inv, onClose }: { inv: Invitation | null; onClose: () => void }) {
  return (
    <Dialog
      open={inv !== null}
      onClose={onClose}
      backdropClose={false}
      title="Invitation sent"
      description={inv ? `We emailed ${inv.deliver_to ?? inv.email}. If email is not set up on this server, send them this link yourself; it is shown only now.` : undefined}
      footer={
        <Button variant="primary" onClick={onClose}>
          Done
        </Button>
      }
    >
      {inv?.accept_url ? <CopyField label="Invitation link" value={inv.accept_url} /> : null}
    </Dialog>
  );
}
