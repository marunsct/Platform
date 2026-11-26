// SPDX-License-Identifier: Apache-2.0
import { Link } from "@tanstack/react-router";
import { useCurrentTenant } from "./queries";

/** How people get into an organisation, shown to those who can invite them. */
export function JoinPolicy() {
  const { tid } = useCurrentTenant();
  return (
    <p className="mb-4 text-[13px] text-fg-muted">
      Invite people, whether or not they already have an account: they join when they accept. Adding an account directly, or
      creating one with a temporary password, is only for installation operators and for addresses in a{" "}
      <Link to="/t/$tid/sso" params={{ tid }} className="underline">
        domain this organisation has verified
      </Link>
      , and is not done in this portal.
    </p>
  );
}
