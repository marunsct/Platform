// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import { useCurrentTenant } from "./queries";
import { LoadingRows, NeedAdmin, PageHeader } from "./states";

/**
 * A page only owners and admins may open. Others get the "need admin" state instead of the page: its queries would
 * be refused, and a query left disabled would show as loading for ever.
 */
export function AdminPage({ title, what, children }: { title: string; what: string; children: ReactNode }) {
  const { loading, canView } = useCurrentTenant();
  if (loading || !canView) {
    return (
      <>
        <PageHeader title={title} />
        {loading ? <LoadingRows /> : <NeedAdmin what={what} />}
      </>
    );
  }
  return <>{children}</>;
}
