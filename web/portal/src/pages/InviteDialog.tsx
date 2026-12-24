// SPDX-License-Identifier: Apache-2.0
// Inviting someone, and the link of an invitation: used by Invitations, Members and the operator's owner invitation.
import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { CollectionPicker, NoAccessAlert, useCollections, useEnabledApps } from "../app/collections";
import { useApp } from "../app/context";
import { keys, useCurrentTenant } from "../app/queries";
import { errorText } from "../app/states";
import { TENANT_ROLES, type Invitation, type InvitedRole, type TenantRole } from "../lib/types";
import { Button, CopyField, Dialog, Field, FormDialog, Input, Select } from "../ui";

export function InviteDialog({
  open,
  onClose,
  onSent,
  initial,
}: {
  open: boolean;
  onClose: () => void;
  onSent: (inv: Invitation) => void;
  /** Values from a link, filled in when the dialog opens; nothing is sent until the person does. */
  initial?: { email?: string; tenant_role?: string };
}) {
  const { ep } = useApp();
  const { tid, isOwner } = useCurrentTenant();
  const qc = useQueryClient();
  const [email, setEmail] = useState("");
  const [role, setRole] = useState<TenantRole>("member");
  const [appRoles, setAppRoles] = useState<Record<string, string>>({});
  const [chosen, setChosen] = useState<string[]>([]);
  const [error, setError] = useState("");
  const [filled, setFilled] = useState("");
  const link = open && (initial?.email || initial?.tenant_role) ? JSON.stringify(initial) : "";
  if (link !== filled) {
    setFilled(link);
    if (link) {
      setEmail(initial?.email ?? "");
      setRole(TENANT_ROLES.find((r) => r === initial?.tenant_role && r !== "owner") ?? "member");
      setAppRoles({});
      setChosen([]);
      setError("");
    }
  }
  const apps = useEnabledApps(tid, open).list;
  const collections = useCollections(tid, open).data ?? [];
  // owners hold every app's owner role; everyone else gets what is named here, or by "everyone who joins"
  const nothing = role !== "owner" && !chosen.length && !Object.values(appRoles).some(Boolean) && !collections.some((c) => c.on_join && c.items.length);
  const invite = useMutation({
    mutationFn: () => {
      const app_roles: InvitedRole[] = Object.entries(appRoles)
        .filter(([, r]) => r)
        .map(([app, r]) => ({ app, role: r }));
      const body = { email: email.trim(), tenant_role: role, app_roles, ...(chosen.length ? { collections: chosen } : {}) };
      return ep.invite(tid, body);
    },
    onSuccess: (inv) => {
      void qc.invalidateQueries({ queryKey: keys.invitations(tid) });
      setEmail("");
      setAppRoles({});
      setChosen([]);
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
          {collections.length > 0 ? <CollectionPicker collections={collections} value={chosen} onChange={setChosen} /> : null}
          {apps.length > 0 ? (
            <fieldset className="flex flex-col gap-2">
              <legend className="mb-2 text-small font-medium text-fg">App roles</legend>
              {apps.map((a) => (
                <div key={a.slug} className="grid grid-cols-[1fr_1.3fr] items-center gap-3">
                  <span className="truncate text-body text-fg-muted">{a.name}</span>
                  <Select aria-label={`Role in ${a.name}`} value={appRoles[a.slug] ?? ""} onChange={(e) => setAppRoles({ ...appRoles, [a.slug]: e.target.value })}>
                    <option value="">No role</option>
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
          {nothing ? <NoAccessAlert /> : null}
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
      once={!!inv?.accept_url}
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
