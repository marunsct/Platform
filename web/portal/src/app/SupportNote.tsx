// SPDX-License-Identifier: Apache-2.0
import { Link } from "@tanstack/react-router";
import { until, useEndSupport, useOperatorSupport } from "./support";
import { Button } from "../ui";

/** The note above an organisation's pages for an operator who is not a member of it. */
export function SupportNote({ tid }: { tid: string }) {
  const { active } = useOperatorSupport(tid);
  const end = useEndSupport(tid);
  return (
    <div role="note" className="mb-6 flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-bg-subtle px-3 py-2 text-[13px] text-fg-muted">
      {active ? (
        <>
          <p>
            <strong className="font-medium text-fg">Support access until {until(active.expires_at!)}, read-only.</strong> You are not a member of
            this organisation; what you open here is listed for its owners.
          </p>
          <Button size="sm" loading={end.isPending} onClick={() => end.mutate(active.id)}>
            End now
          </Button>
        </>
      ) : (
        <p>
          You are not a member of this organisation. As an installation operator you can rename it; its other pages open only with
          support access it approved, and are read-only.{" "}
          <Link to="/operator/tenants/$tenantId" params={{ tenantId: tid }} className="text-accent hover:underline">
            Support access
          </Link>
        </p>
      )}
    </div>
  );
}
