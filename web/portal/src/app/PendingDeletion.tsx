// SPDX-License-Identifier: Apache-2.0
// An organisation that was deleted and can still be restored: this stands in for all its pages, since the API refuses
// its members everything but reading it and restoring it (spec §5.3).
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Button, EmptyState, useToast } from "../ui";
import { useApp } from "./context";
import { keys } from "./queries";
import { errorText, formatDateTime } from "./states";
import type { Tenant } from "../lib/types";
import { t } from "../i18n";

export function PendingDeletion({ tenant, owner }: { tenant: Tenant; owner: boolean }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const restore = useMutation({
    mutationFn: () => ep.restoreTenant(tenant.id),
    onSuccess: () => toast.success(t("{organisation} restored", { organisation: tenant.name })),
    onError: (e) => toast.error(t("Couldn't restore the organisation"), errorText(e)),
    onSettled: () => Promise.all([qc.invalidateQueries({ queryKey: keys.tenants }), qc.resetQueries({ queryKey: keys.tenant(tenant.id) })]),
  });
  const when = tenant.purge_after ? formatDateTime(tenant.purge_after) : t("the grace period");
  return (
    <EmptyState
      illustration="list"
      size="page"
      title={t("{organisation} is pending deletion", { organisation: tenant.name })}
      action={
        owner ? (
          <Button variant="primary" loading={restore.isPending} onClick={() => restore.mutate()}>
            {t("Restore organisation")}
          </Button>
        ) : undefined
      }
    >
      {owner
        ? t("Nobody can use it. Its data is deleted for good after {when}. You can restore it until then.", { when })
        : t("Nobody can use it. Its data is deleted for good after {when}. Until then an owner can restore it.", { when })}
    </EmptyState>
  );
}
