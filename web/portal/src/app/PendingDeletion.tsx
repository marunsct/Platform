// SPDX-License-Identifier: Apache-2.0
// An organisation that was deleted and can still be restored: this stands in for all its pages, since the API refuses
// its members everything but reading it and restoring it (spec §5.3).
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Trash2 } from "lucide-react";
import { Button, EmptyState, useToast } from "../ui";
import { useApp } from "./context";
import { keys } from "./queries";
import { errorText, formatDateTime } from "./states";
import type { Tenant } from "../lib/types";

export function PendingDeletion({ tenant: t, owner }: { tenant: Tenant; owner: boolean }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const restore = useMutation({
    mutationFn: () => ep.restoreTenant(t.id),
    onSuccess: () => toast.success(`${t.name} restored`),
    onError: (e) => toast.error("Couldn't restore the organisation", errorText(e)),
    onSettled: () => Promise.all([qc.invalidateQueries({ queryKey: keys.tenants }), qc.resetQueries({ queryKey: keys.tenant(t.id) })]),
  });
  return (
    <EmptyState
      icon={<Trash2 />}
      title={`${t.name} is pending deletion`}
      action={
        owner ? (
          <Button variant="primary" loading={restore.isPending} onClick={() => restore.mutate()}>
            Restore organisation
          </Button>
        ) : undefined
      }
    >
      Nobody can use it. Its data is deleted for good after {t.purge_after ? formatDateTime(t.purge_after) : "the grace period"}.
      {owner ? " You can restore it until then." : " Until then an owner can restore it."}
    </EmptyState>
  );
}
