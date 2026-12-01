// SPDX-License-Identifier: Apache-2.0
// The organisation's part of the assistant (docs/review/2026-11-29-assistant.md §12.3): its owners turn it on or off,
// and owners and admins see what is sent, to whom, and this month's use against the plan
// (docs/review/2026-11-30-assistant-ux.md §4.13).
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { EyeOff, Lock, Send, type LucideIcon } from "lucide-react";
import { availability, useAssistantOpener, type Availability } from "../../app/assistant";
import { useApp } from "../../app/context";
import { keys, queries, useCurrentTenant } from "../../app/queries";
import { errorText } from "../../app/states";
import type { Tenant } from "../../lib/types";
import { Button, Card, Meter, RadioCards, Section, useToast } from "../../ui";

type Setting = NonNullable<Availability["organisation"]>["setting"];

const SETTINGS: Record<Setting, string> = { default: "Follow the installation", on: "On", off: "Off" };

const DESCRIPTIONS: Record<Setting, string> = {
  default: "As the installation's operators have set it for organisations that do not choose.",
  on: "Everyone in the organisation can use it.",
  off: "Nobody in the organisation sees it.",
};

const DATA: { icon: LucideIcon; title: string; text: string }[] = [
  { icon: Send, title: "What is sent", text: "What people type and what the assistant reads to answer go to the model. Names, email addresses and roles can be among it." },
  { icon: EyeOff, title: "What is never sent", text: "Secrets, keys and one-time links. A message or form value that seems to hold one is refused, and secrets in what the assistant reads are removed first." },
  {
    icon: Lock,
    title: "Who sees conversations",
    text: "Only the person who had them. The assistant acts with that person's own permissions; changes they confirm are marked in the audit log.",
  },
];

/**
 * What following the installation comes to, where the server's answer says: only while the organisation follows it,
 * and not where something else (its plan, its state) keeps the assistant off.
 */
function resolved(status: Availability): string {
  if (status.organisation?.setting !== "default") return "";
  if (status.enabled) return " (currently on)";
  return status.reason === "organisation" ? " (currently off)" : "";
}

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
  const open = useAssistantOpener();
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
  const name = (v: Setting) => (v === "default" ? SETTINGS.default + resolved(status) : SETTINGS[v]);
  return (
    <Section title="Assistant" label="Assistant" description="An assistant in the portal that answers questions about the product and, after you confirm, makes changes for you.">
      <Card className="flex flex-col gap-4 p-4">
        {organisation.can_change ? (
          <RadioCards
            label="Assistant in this organisation"
            value={shown}
            disabled={!tenant.data}
            // not disabled while saving, so that the focus stays on the choice: a second one waits for the first
            onChange={(to) => {
              if (!change.isPending) change.mutate(to);
            }}
            options={(Object.keys(SETTINGS) as Setting[]).map((value) => ({ value, label: name(value), description: DESCRIPTIONS[value] }))}
          />
        ) : (
          <p className="text-body text-fg">
            {name(organisation.setting)} <span className="text-small text-fg-muted">(only owners change this)</span>
          </p>
        )}
        <p className="text-body text-fg-muted">{status.enabled ? "It is in use in this organisation." : ((status.reason && NOT_IN_USE[status.reason]) ?? "It is not in use at the moment.")}</p>
        <ul aria-label="Data and privacy" className="flex flex-col gap-3">
          {DATA.map(({ icon: Icon, title, text }) => (
            <li key={title} className="flex items-start gap-2.5">
              <Icon aria-hidden className="mt-0.5 size-4 shrink-0 text-fg-muted" />
              <div className="min-w-0 text-small">
                <p className="font-medium text-fg">{title}</p>
                <p className="text-fg-muted">{text}</p>
              </div>
            </li>
          ))}
        </ul>
        {status.label ? <p className="text-small font-medium break-words text-fg">{status.label}</p> : null}
        <Meter label="Used this month" used={organisation.month_tokens} limit={organisation.month_token_limit} unit="tokens" />
        {status.enabled && open ? (
          <Button className="self-start" onClick={() => open()}>
            Open the assistant
          </Button>
        ) : null}
      </Card>
    </Section>
  );
}
