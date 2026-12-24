// SPDX-License-Identifier: Apache-2.0
// The installation's chain of the audit log: apps, plans, users, refused operator calls, and a copy of what operators
// did to tenants. Tenants' own logs are theirs (support access, spec §5.3).
import { BadgeCheck } from "lucide-react";
import { AuditLog, useAuditFilter, useVerify } from "../app/AuditLog";
import { PageHeader } from "../app/states";
import { Button } from "../ui";
import { operatorKeys, useOperatorApi } from "./api";

export function InstallationAuditPage() {
  const api = useOperatorApi();
  const filter = useAuditFilter();
  const verify = useVerify(api.verifyAudit);
  return (
    <>
      <PageHeader
        title="Audit log"
        description="The installation's own tamper-evident chain: apps, plans, users, and what operators did to organisations (actions starting operator.). Organisations' logs are not shown here."
        actions={
          <Button icon={<BadgeCheck className="size-3.5" />} loading={verify.isPending} onClick={() => verify.mutate()}>
            Verify chain
          </Button>
        }
      />
      <AuditLog filter={filter} queryKey={operatorKeys.audit} load={api.audit} />
    </>
  );
}
