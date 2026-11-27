// SPDX-License-Identifier: Apache-2.0
// The security part of Settings: the organisation's security policy (spec §13.4) and, for owners, whether single
// sign-on is required.
import { useState, type FormEvent } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useApp } from "../app/context";
import { keys, useCurrentTenant } from "../app/queries";
import { useConnection } from "../app/sso";
import { Card, QueryView, errorText } from "../app/states";
import { ApiError } from "../lib/api";
import type { SSOConnection, SecurityPolicy, SecurityPolicyBody } from "../lib/types";
import { Button, ConfirmDialog, Field, Input, Textarea, useToast } from "../ui";

/** A session limit is typed in minutes and sent in seconds. */
const minutes = (seconds: number | null) => (seconds === null ? "" : String(Number((seconds / 60).toFixed(2))));

/** The seconds to send: what is stored while the field is untouched, so that nothing is rounded behind anyone's back. */
function seconds(typed: string, stored: number | null): number | null | undefined {
  const t = typed.trim();
  if (t === minutes(stored)) return stored;
  if (!t) return null;
  const n = Number(t);
  return Number.isFinite(n) && n > 0 ? Math.round(n * 60) : undefined; // undefined: not a number of minutes
}

const list = (typed: string) => typed.split(/[\s,;]+/).filter(Boolean);

function PolicyForm({ tid, policy: p, editable, owner }: { tid: string; policy: SecurityPolicy; editable: boolean; owner: boolean }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [mfa, setMFA] = useState(p.require_mfa);
  const [maxAge, setMaxAge] = useState(minutes(p.session_max_age));
  const [idle, setIdle] = useState(minutes(p.idle_timeout));
  const [domains, setDomains] = useState(p.allowed_email_domains.join("\n"));
  const [ranges, setRanges] = useState(p.ip_allowlist.join("\n"));
  const [invalid, setInvalid] = useState("");
  const save = useMutation({
    mutationFn: (body: SecurityPolicyBody) => ep.putSecurityPolicy(tid, body, p.version),
    onSuccess: (after) => {
      qc.setQueryData(keys.securityPolicy(tid), after);
      toast.success("Security policy saved");
    },
    // someone else changed it: read it again, so that the next try starts from what is stored
    onError: (e) => {
      if (e instanceof ApiError && (e.status === 409 || e.status === 412)) void qc.invalidateQueries({ queryKey: keys.securityPolicy(tid) });
    },
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const session_max_age = seconds(maxAge, p.session_max_age);
    const idle_timeout = seconds(idle, p.idle_timeout);
    if (session_max_age === undefined || idle_timeout === undefined) return setInvalid("Give session times as a number of minutes, or leave them empty.");
    setInvalid("");
    save.mutate({ require_mfa: mfa, session_max_age, idle_timeout, allowed_email_domains: list(domains), ip_allowlist: list(ranges) });
  };
  const error = invalid || (save.error ? errorText(save.error) : "");
  return (
    <Card className="p-4">
      <form onSubmit={submit} aria-label="Security policy" noValidate>
        <fieldset disabled={!editable || save.isPending} className="flex flex-col gap-4">
          <label className="flex items-center gap-2 text-[13px] text-fg">
            <input type="checkbox" checked={mfa} onChange={(e) => setMFA(e.target.checked)} />
            Require a second factor
          </label>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="Longest sign-in, in minutes" hint="From 5 minutes to 90 days. Empty: the installation's own limit.">
              {(id) => <Input id={id} inputMode="decimal" value={maxAge} onChange={(e) => setMaxAge(e.target.value)} />}
            </Field>
            <Field label="Sign out after idle, in minutes" hint="From 1 minute to 30 days. Empty: the installation's own limit.">
              {(id) => <Input id={id} inputMode="decimal" value={idle} onChange={(e) => setIdle(e.target.value)} />}
            </Field>
            <Field label="Email domains that may be invited" hint="One per line; subdomains count. Empty: any address.">
              {(id) => <Textarea id={id} rows={3} placeholder="acme.com" value={domains} onChange={(e) => setDomains(e.target.value)} />}
            </Field>
            <Field label="IP allow-list" hint={`Addresses or CIDR ranges members may use the API from, one per line. Empty: anywhere.${owner ? "" : " Only owners change this."}`}>
              {(id) => <Textarea id={id} rows={3} placeholder="203.0.113.0/24" className="font-mono" readOnly={!owner} value={ranges} onChange={(e) => setRanges(e.target.value)} />}
            </Field>
          </div>
          {error ? (
            <p role="alert" className="text-xs text-danger">
              {error}
            </p>
          ) : null}
          {editable ? (
            <div>
              <Button type="submit" variant="primary" loading={save.isPending}>
                Save security policy
              </Button>
            </div>
          ) : (
            <p className="text-xs text-fg-muted">Only owners and admins of this organisation change this.</p>
          )}
        </fieldset>
      </form>
    </Card>
  );
}

function RequireSSO({ tid, connection: c }: { tid: string; connection: SSOConnection }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [asking, setAsking] = useState(false);
  const change = useMutation({
    mutationFn: (only: boolean) => ep.setSSOOnly(tid, only, c.version),
    onSuccess: (after) => {
      qc.setQueryData(keys.sso(tid), after);
      toast.success(after.sso_only ? "Single sign-on is now required" : "Single sign-on is no longer required");
    },
    onError: () => void qc.invalidateQueries({ queryKey: keys.sso(tid) }),
    onSettled: () => setAsking(false),
  });
  return (
    <>
      <label className="flex items-center gap-2 text-[13px] text-fg">
        <input type="checkbox" checked={c.sso_only} disabled={change.isPending} onChange={(e) => (e.target.checked ? setAsking(true) : change.mutate(false))} />
        Require single sign-on
      </label>
      {change.error ? (
        <p role="alert" className="mt-2 text-xs text-danger">
          {errorText(change.error)}
        </p>
      ) : null}
      <ConfirmDialog
        open={asking}
        onClose={() => setAsking(false)}
        onConfirm={() => change.mutate(true)}
        loading={change.isPending}
        title="Require single sign-on?"
        description={`People with an address in your verified domains can then sign in only through ${c.display_name}. Owners keep password and passkey sign-in, with a second factor, in case it breaks. Sessions already open continue until they end.`}
        confirmLabel="Require it"
      />
    </>
  );
}

function SingleSignOn({ tid, owner }: { tid: string; owner: boolean }) {
  const connection = useConnection(tid);
  return (
    <section aria-label="Single sign-on only" className="mt-8">
      <h2 className="text-sm font-semibold text-fg">Single sign-on only</h2>
      <p className="mt-1 mb-3 text-[13px] text-fg-muted">
        Whether people in your verified domains must sign in through your identity provider, with no password or social sign-in.
      </p>
      <QueryView query={connection} forbidden="see single sign-on" rows={1}>
        {(c) => (
          <Card className="p-4">
            {!c ? (
              <>
                <label className="flex items-center gap-2 text-[13px] text-fg-muted">
                  <input type="checkbox" checked={false} disabled readOnly />
                  Require single sign-on
                </label>
                <p className="mt-2 text-xs text-fg-muted">
                  Connect an identity provider first, under{" "}
                  <Link to="/t/$tid/sso" params={{ tid }} className="text-accent hover:underline">
                    Single sign-on
                  </Link>
                  .{owner ? "" : " Only owners can do that and require it."}
                </p>
              </>
            ) : owner ? (
              <RequireSSO tid={tid} connection={c} />
            ) : (
              <p className="text-[13px] text-fg">
                {c.sso_only ? "Single sign-on is required" : "Single sign-on is not required"} <span className="text-xs text-fg-muted">(only owners change this)</span>
              </p>
            )}
          </Card>
        )}
      </QueryView>
    </section>
  );
}

export function SecuritySettings({ tid }: { tid: string }) {
  const { ep } = useApp();
  const { canManage, isOwner } = useCurrentTenant();
  const policy = useQuery({ queryKey: keys.securityPolicy(tid), queryFn: () => ep.securityPolicy(tid) });
  return (
    <>
      <section aria-label="Sign-in and network rules" className="mt-8">
        <h2 className="text-sm font-semibold text-fg">Security policy</h2>
        <p className="mt-1 mb-3 text-[13px] text-fg-muted">
          The second factor and session limits apply at the next sign-in or token refresh; the email domains to new invitations; the IP allow-list to members within seconds.
        </p>
        <QueryView query={policy} forbidden="see the security policy" rows={3}>
          {(p) => <PolicyForm key={p.version} tid={tid} policy={p} editable={canManage} owner={isOwner} />}
        </QueryView>
      </section>
      <SingleSignOn tid={tid} owner={isOwner} />
    </>
  );
}
