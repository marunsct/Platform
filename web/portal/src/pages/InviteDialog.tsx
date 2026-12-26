// SPDX-License-Identifier: Apache-2.0
// Inviting one person or several at once, and the link of an invitation: used by Invitations, Members and the operator's owner invitation.
import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { CollectionPicker, NoAccessAlert, useCollections, useEnabledApps } from "../app/collections";
import { useApp } from "../app/context";
import { keys, useCurrentTenant } from "../app/queries";
import { errorText } from "../app/states";
import { sentence } from "../lib/errors";
import { TENANT_ROLES, type Invitation, type InvitedRole, type TenantRole } from "../lib/types";
import { Button, CopyField, Dialog, Field, FormDialog, InlineAlert, Select, Textarea } from "../ui";

/** What became of the addresses of one bulk request (POST …/invitations:bulk). */
interface BulkResult {
  invited: number;
  failed: number;
  results: { row: number; email: string; status: "invited" | "error"; error?: string; accept_url?: string }[];
}

/** What to do with a link that is shown once: maturad mails it, or cannot (or, asked by an older portal page, does not say). */
function linkAdvice(mail: boolean | undefined, whom: string, many: boolean): string {
  const links = many ? "the links are" : "it is";
  if (mail === false) return `This installation sends no email. ${many ? "Send each person their link yourself" : `Send ${whom} this link yourself`}; ${links} shown only now.`;
  if (mail) return `We are emailing ${whom}. You can also pass ${many ? "a link" : "the link"} on yourself; ${links} shown only now.`;
  return `We emailed ${whom}. If email is not set up on this server, ${many ? "send each person their link" : "send them this link"} yourself; ${links} shown only now.`;
}

/** The most addresses one request takes. */
const MOST = 500;

/** The addresses in what was typed or pasted, each once whatever its case. */
function addresses(text: string): string[] {
  const seen = new Set<string>();
  return text.split(/[\s,;]+/).filter((a) => a && !seen.has(a.toLowerCase()) && seen.add(a.toLowerCase()));
}

const csvLine = (values: string[]) => values.map((v) => `"${v.replaceAll('"', '""')}"`).join(",") + "\r\n";

function BulkDialog({ sent, onClose }: { sent: BulkResult | null; onClose: () => void }) {
  const { config } = useApp();
  const invited = sent?.results.filter((r) => r.status === "invited") ?? [];
  const refused = sent?.results.filter((r) => r.status === "error") ?? [];
  return (
    <Dialog
      open={sent !== null}
      onClose={onClose}
      backdropClose={false}
      once={invited.length > 0}
      size="lg"
      title={sent ? `${sent.invited} of ${sent.results.length} invited` : ""}
      description={invited.length ? linkAdvice(config.mail, "them", true) : undefined}
      footer={
        <Button variant="primary" onClick={onClose}>
          Done
        </Button>
      }
    >
      {refused.length ? (
        <InlineAlert tone="danger" title="Not invited">
          <ul aria-label="Not invited" className="list-disc pl-5">
            {refused.map((r) => (
              <li key={r.row} className="break-words">
                {r.email}: {sentence(r.error ?? "")}
              </li>
            ))}
          </ul>
        </InlineAlert>
      ) : null}
      {invited.map((r) => (r.accept_url ? <CopyField key={r.row} label={`Link for ${r.email}`} value={r.accept_url} copyLabel={`Copy the link for ${r.email}`} /> : null))}
    </Dialog>
  );
}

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
  const list = addresses(email);
  const [bulk, setBulk] = useState<BulkResult | null>(null);
  const invite = useMutation({
    mutationFn: async () => {
      const app_roles: InvitedRole[] = Object.entries(appRoles)
        .filter(([, r]) => r)
        .map(([app, r]) => ({ app, role: r }));
      if (list.length === 1) {
        onSent(await ep.invite(tid, { email: list[0]!, tenant_role: role, app_roles, ...(chosen.length ? { collections: chosen } : {}) }));
        return;
      }
      const names = chosen.map((id) => collections.find((c) => c.id === id)?.name ?? "");
      const rest = [role, app_roles.map((r) => `${r.app}:${r.role}`).join(";"), names.join(";")];
      const csv = "email,tenant_role,app_roles,collections\r\n" + list.map((a) => csvLine([a, ...rest])).join("");
      setBulk(await ep.client.request<BulkResult>("POST", `/v1/tenants/${encodeURIComponent(tid)}/invitations:bulk`, { csv }));
      onClose();
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.invitations(tid) });
      setEmail("");
      setAppRoles({});
      setChosen([]);
      setRole("member");
    },
    onError: (e) => {
      void qc.invalidateQueries({ queryKey: keys.invitations(tid) }); // it may have been sent though the reply was lost
      setError(errorText(e));
    },
  });
  const submit = () => {
    setError("");
    if (!list.length || (list.length === 1 && !/^[^\s@]+@[^\s@]+$/.test(list[0]!))) return setError("Enter an email address.");
    if (list.length > MOST) return setError(`Enter at most ${MOST} addresses at a time.`);
    // several at once name collections in one list, separated by ";"
    const unnamable = list.length > 1 ? collections.find((c) => chosen.includes(c.id) && c.name.includes(";")) : undefined;
    if (unnamable) return setError(`“${unnamable.name}” has a semicolon in its name, so it cannot be given to several people at once. Rename the collection, or invite people one at a time.`);
    invite.mutate();
  };
  return (
    <>
      <FormDialog
        open={open}
        onClose={onClose}
        title="Invite someone"
        description="They get a link to join, by email where this installation sends mail. They sign in, or create an account, with this address."
        submitLabel={list.length > 1 ? `Send ${list.length} invitations` : "Send invitation"}
        loading={invite.isPending}
        error={error || undefined}
        fields={{ email: /email|address/i }}
        onSubmit={submit}
      >
        {(errors) => (
          <>
            <Field label="Email" error={errors.email} hint="For several people, separate the addresses with commas, spaces or new lines. All get what you choose below.">
              {(id) => (
                <Textarea
                  id={id}
                  rows={2}
                  inputMode="email"
                  autoComplete="off"
                  autoCapitalize="none"
                  spellCheck={false}
                  autoFocus
                  placeholder="name@company.com"
                  value={email}
                  onChange={(e) => setEmail(e.target.value)}
                />
              )}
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
      <BulkDialog sent={bulk} onClose={() => setBulk(null)} />
    </>
  );
}

export function LinkDialog({ inv, onClose }: { inv: Invitation | null; onClose: () => void }) {
  const { config } = useApp();
  return (
    <Dialog
      open={inv !== null}
      onClose={onClose}
      backdropClose={false}
      once={!!inv?.accept_url}
      title={config.mail === false ? "Invitation made" : "Invitation sent"}
      description={inv ? linkAdvice(config.mail, inv.deliver_to ?? inv.email, false) : undefined}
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
