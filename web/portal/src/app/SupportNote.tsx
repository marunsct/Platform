// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import { Link } from "@tanstack/react-router";
import { until, useEndSupport, useOperatorSupport } from "./support";
import { Banner, Button } from "../ui";

/** What an operator who is not a member has only with the support access the organisation approved. */
export function WhileSupported({ tid, children }: { tid: string; children: ReactNode }) {
  return useOperatorSupport(tid).active ? children : null;
}

/** The note above an organisation's pages for an operator who is not a member of it. */
export function SupportNote({ tid }: { tid: string }) {
  const { active } = useOperatorSupport(tid);
  const end = useEndSupport(tid);
  return (
    <Banner
      role="note"
      actions={
        active ? (
          <Button size="sm" loading={end.isPending} onClick={() => end.mutate(active.id)}>
            End now
          </Button>
        ) : null
      }
    >
      {active ? (
        <p>
          <strong className="font-medium">Support access until {until(active.expires_at!)}, read-only.</strong> You are not a member of this
          organisation; what you open here is listed for its owners.
        </p>
      ) : (
        <p>
          You are not a member of this organisation. As an installation operator you can rename it; its other pages open only with
          support access it approved, and are read-only.{" "}
          <Link to="/operator/tenants/$tenantId" params={{ tenantId: tid }} className="text-accent-text underline">
            Support access
          </Link>
        </p>
      )}
    </Banner>
  );
}
