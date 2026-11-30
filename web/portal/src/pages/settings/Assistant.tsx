// SPDX-License-Identifier: Apache-2.0
// The organisation's part of the assistant (docs/review/2026-11-29-assistant.md §12.3): its owners turn it on or off,
// and owners and admins see what is sent, to whom, and this month's use against the plan.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { availability, type Availability } from "../../app/assistant";
import { useApp } from "../../app/context";
import { keys, queries, useCurrentTenant } from "../../app/queries";
import { errorText } from "../../app/states";
import type { Tenant } from "../../lib/types";
import { Card, Field, Meter, Section, Select, useToast } from "../../ui";

type Setting = NonNullable<Availability["organisation"]>["setting"];

const SETTINGS: Record<Setting, string> = { default: "The installation's default", on: "On", off: "Off" };

const NOT_IN_USE: Partial<Record<NonNullable<Availability["reason"]>, string>> = {
  organisation: "It is off in this organisation.",
  plan: "The organisation's plan does not include it.",
  inactive: "The organisation is not active.",
};

/** The organisation's assistant settings; undefined where there is nothing to show (no assistant, or not for this role). */
export function useAssistantSettings(tid: string): Availability | undefined {
  const { ep } = useApp();
  // the server shows the organisation's part to its owners and admins only; an operator who is not a member is refused
  const { entry } = useCurrentTenant();
  const manager = entry?.tenant_role === "owner" || entry?.tenant_role === "admin";
  const status = useQuery({ ...availability(ep, tid), enabled: manager });
  return status.data?.organisation ? status.data : undefined;
}

export function AssistantSettings({ tid, status }: { tid: string; status: Availability }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const tenant = useQuery(queries.tenant(ep, tid));
  const organisation = status.organisation!;
  const change = useMutation({
    mutationFn: (to: Setting) => ep.client.patch<Tenant>(`/v1/tenants/${encodeURIComponent(tid)}`, { assistant: to }, tenant.data?.version),
    onSuccess: (t) => {
      qc.setQueryData(keys.tenant(tid), t);
      toast.success("Assistant setting saved");
    },
    onError: (e) => {
      toast.error("Couldn't save the setting", errorText(e));
      void qc.invalidateQueries({ queryKey: keys.tenant(tid) });
    },
    // the top bar's button and this section follow what the server now says
    onSettled: () => qc.invalidateQueries({ queryKey: availability(ep, tid).queryKey }),
  });
  const shown = change.isPending ? change.variables : organisation.setting;
  return (
    <Section title="Assistant" label="Assistant" description="An assistant in the portal that answers questions about the product and, after you confirm, makes changes for you.">
      <Card className="flex flex-col gap-3 p-4">
        {organisation.can_change ? (
          <div className="max-w-xs">
            <Field label="Assistant in this organisation">
              {(id) => (
                <Select id={id} value={shown} disabled={change.isPending || !tenant.data} onChange={(e) => change.mutate(e.target.value as Setting)}>
                  {Object.entries(SETTINGS).map(([value, label]) => (
                    <option key={value} value={value}>
                      {label}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
          </div>
        ) : (
          <p className="text-body text-fg">
            {SETTINGS[organisation.setting]} <span className="text-small text-fg-muted">(only owners change this)</span>
          </p>
        )}
        <p className="text-body text-fg-muted">{status.enabled ? "It is in use in this organisation." : ((status.reason && NOT_IN_USE[status.reason]) ?? "It is not in use at the moment.")}</p>
        <div className="text-small text-fg-muted">
          {status.label ? <p className="font-medium break-words text-fg">{status.label}</p> : null}
          <p>
            When someone uses it, what they type and what it reads to answer (members' names, email addresses and roles can be among it) is sent to that model. Secrets are removed first. It
            acts only with that person's own permissions, changes are confirmed by them and marked in the audit log, and conversations are visible only to the person who had them.
          </p>
        </div>
        <Meter label="Used this month" used={organisation.month_tokens} limit={organisation.month_token_limit} unit="tokens" />
      </Card>
    </Section>
  );
}
