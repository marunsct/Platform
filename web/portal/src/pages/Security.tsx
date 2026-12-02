// SPDX-License-Identifier: Apache-2.0
// The security part of Settings: the organisation's security policy (spec §13.4) and, for owners, whether single
// sign-on is required.
import { useState, type FormEvent } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useApp } from "../app/context";
import { keys, queries, useCurrentTenant } from "../app/queries";
import { useConnection } from "../app/sso";
import { Card, QueryView, errorText } from "../app/states";
import { ApiError } from "../lib/api";
import type { SSOConnection, SecurityPolicy, SecurityPolicyBody } from "../lib/types";
import { Button, Checkbox, ConfirmDialog, Field, InlineAlert, Input, Section, Textarea, useToast } from "../ui";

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
  // the policy that waits for a yes: it turns the second-factor rule off
  const [asking, setAsking] = useState<SecurityPolicyBody | null>(null);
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
    onSettled: () => setAsking(null),
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const session_max_age = seconds(maxAge, p.session_max_age);
    const idle_timeout = seconds(idle, p.idle_timeout);
    if (session_max_age === undefined || idle_timeout === undefined) return setInvalid("Give session times as a number of minutes, or leave them empty.");
    setInvalid("");
    const body = { require_mfa: mfa, session_max_age, idle_timeout, allowed_email_domains: list(domains), ip_allowlist: list(ranges) };
    if (p.require_mfa && !mfa) return setAsking(body);
    save.mutate(body);
  };
  const error = invalid || (save.error ? errorText(save.error) : "");
  return (
    <Card className="p-4">
      <form onSubmit={submit} aria-label="Security policy" noValidate>
        <fieldset disabled={!editable || save.isPending} className="flex flex-col gap-4">
          <div className="flex flex-col gap-1">
            {/* turning the rule off is the owners' decision; admins may turn it on (decision D1) */}
            <Checkbox
              label="Require a second factor"
              description={p.require_mfa && !owner ? "Only owners turn this off." : undefined}
              checked={mfa}
              disabled={p.require_mfa && !owner}
              onChange={(e) => setMFA(e.target.checked)}
            />
            {mfa && !p.require_mfa ? (
              <p role="note" className="text-small text-fg-muted">
                Members without a second factor set one up at their next sign-in, and apps refuse sessions without one until they do.
              </p>
            ) : null}
            {p.require_mfa && !mfa ? (
              <InlineAlert tone="warning">People will sign in with a password alone. A second factor someone has set up is still asked for.</InlineAlert>
            ) : null}
          </div>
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
            <InlineAlert tone="danger" role="alert">
              {error}
            </InlineAlert>
          ) : null}
          {editable ? (
            <div>
              <Button type="submit" variant="primary" loading={save.isPending}>
                Save security policy
              </Button>
            </div>
          ) : (
            <p className="text-small text-fg-muted">Only owners and admins of this organisation change this.</p>
          )}
        </fieldset>
      </form>
      <ConfirmDialog
        open={asking !== null}
        onClose={() => setAsking(null)}
        onConfirm={() => asking && save.mutate(asking)}
        loading={save.isPending}
        danger
        title="Stop requiring a second factor?"
        description="Members without a second factor will sign in with a password alone, and apps will accept those sessions. A second factor someone has set up is still asked for."
        confirmLabel="Stop requiring it"
      />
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
      <Checkbox label="Require single sign-on" checked={c.sso_only} disabled={change.isPending} onChange={(e) => (e.target.checked ? setAsking(true) : change.mutate(false))} />
      {change.error ? (
        <InlineAlert tone="danger" role="alert" className="mt-2">
          {errorText(change.error)}
        </InlineAlert>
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
    <Section
      title="Single sign-on only"
      label="Single sign-on only"
      description="Whether people in your verified domains must sign in through your identity provider, with no password or social sign-in."
    >
      <QueryView query={connection} forbidden="see single sign-on" rows={1}>
        {(c) => (
          <Card className="p-4">
            {!c ? (
              <>
                <Checkbox label="Require single sign-on" checked={false} disabled readOnly />
                <p className="mt-2 text-small text-fg-muted">
                  Connect an identity provider first, under{" "}
                  <Link to="/t/$tid/sso" params={{ tid }} className="text-accent-text underline">
                    Single sign-on
                  </Link>
                  .{owner ? "" : " Only owners can do that and require it."}
                </p>
              </>
            ) : owner ? (
              <RequireSSO tid={tid} connection={c} />
            ) : (
              <p className="text-body text-fg">
                {c.sso_only ? "Single sign-on is required" : "Single sign-on is not required"} <span className="text-small text-fg-muted">(only owners change this)</span>
              </p>
            )}
          </Card>
        )}
      </QueryView>
    </Section>
  );
}

export function SecuritySettings({ tid }: { tid: string }) {
  const { ep } = useApp();
  const { canManage, isOwner } = useCurrentTenant();
  const policy = useQuery(queries.securityPolicy(ep, tid));
  return (
    <>
      {/* the ids are where Settings' list "On this page" leads */}
      <div id="settings-security" tabIndex={-1} className="scroll-mt-20 outline-none">
        <Section
          title="Security policy"
          label="Sign-in and network rules"
          description="The second factor and session limits apply at the next sign-in or token refresh; the email domains to new invitations; the IP allow-list to members within seconds."
        >
          <QueryView query={policy} forbidden="see the security policy" rows={3}>
            {(p) => <PolicyForm key={p.version} tid={tid} policy={p} editable={canManage} owner={isOwner} />}
          </QueryView>
        </Section>
      </div>
      <div id="settings-sso" tabIndex={-1} className="scroll-mt-20 outline-none">
        <SingleSignOn tid={tid} owner={isOwner} />
      </div>
    </>
  );
}
