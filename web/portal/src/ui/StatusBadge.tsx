// SPDX-License-Identifier: Apache-2.0
// One place that says how a status looks: a tone, an icon and its words, so that a status is never colour alone.
import { Ban, CircleCheck, CircleDashed, CircleDot, CirclePause, CircleSlash, Clock, Hourglass, Trash2, TriangleAlert, XCircle, type LucideIcon } from "lucide-react";
import { Badge, type Tone } from "./Badge";

type Look = [Tone, LucideIcon];

const good: Look = ["success", CircleCheck];
const waiting: Look = ["accent", Clock];
const off: Look = ["neutral", CircleSlash];

const looks = {
  tenant: {
    active: good,
    provisioning: ["neutral", Hourglass],
    suspended: ["warning", CirclePause],
    pending_deletion: ["danger", Hourglass],
    deleting: ["danger", Trash2],
    deleted: ["neutral", Trash2],
  },
  user: { active: good, deactivated: ["warning", CirclePause], deleted: ["neutral", Trash2] },
  webhook: { active: good, failing: ["warning", TriangleAlert], failed: ["danger", XCircle], disabled: off },
  instance: { active: good, draining: ["warning", CirclePause] },
  invitation: { pending: waiting, accepted: good, revoked: ["neutral", Ban], expired: ["warning", Hourglass] },
  binding: { ready: good, failed: ["danger", XCircle], pending: waiting, provisioning: waiting, disabled: off },
  app: { enabled: good, disabled: off },
  support: { pending: waiting, active: good, denied: ["neutral", Ban], revoked: ["neutral", Ban], expired: ["neutral", Hourglass], ended: ["neutral", CircleDashed] },
} satisfies Record<string, Record<string, Look>>;

export type StatusKind = keyof typeof looks;

export interface StatusBadgeProps {
  kind: StatusKind;
  status: string;
  /** The words, when they are not the status with spaces for underscores. */
  label?: string;
  className?: string;
}

export function StatusBadge({ kind, status, label, className }: StatusBadgeProps) {
  const [tone, Icon] = (looks[kind] as Record<string, Look | undefined>)[status] ?? ["neutral", CircleDot];
  return (
    <Badge tone={tone} icon={<Icon aria-hidden />} className={className}>
      {label ?? status.replace(/_/g, " ")}
    </Badge>
  );
}
