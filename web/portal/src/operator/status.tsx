// SPDX-License-Identifier: Apache-2.0
import { t } from "../i18n";
import { Badge } from "../ui";

export const TENANT_STATUSES = ["provisioning", "active", "suspended", "pending_deletion", "deleting", "deleted"];

export const statusLabel = (status: string) => status.replace(/_/g, " ");

export function TenantStatus({ status }: { status: string }) {
  return <Badge tone={status === "active" ? "success" : status === "deleted" || status === "provisioning" ? "neutral" : "warning"}>{t(statusLabel(status))}</Badge>;
}
