// SPDX-License-Identifier: Apache-2.0
import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { useApp } from "./context";
import { queries, useCurrentTenant } from "./queries";
import { Button, InlineAlert } from "../ui";

const HIDDEN = "matura.portal.joinpolicy";

function useHidden(): [boolean, (hidden: boolean) => void] {
  const [hidden, setHidden] = useState(() => {
    try {
      return localStorage.getItem(HIDDEN) === "hidden";
    } catch {
      return false;
    }
  });
  return [
    hidden,
    (next) => {
      setHidden(next);
      try {
        if (next) localStorage.setItem(HIDDEN, "hidden");
        else localStorage.removeItem(HIDDEN);
      } catch {
        // private window: the choice lasts for this page only
      }
    },
  ];
}

/** How people get into an organisation, shown to those who can invite them. It can be folded away, and stays so. */
export function JoinPolicy() {
  const { ep } = useApp();
  const { tid } = useCurrentTenant();
  const [hidden, setHidden] = useHidden();
  const links = useQuery(queries.signupLinks(ep, tid));
  const open = links.data?.items.filter((l) => l.state === "active").length;
  return (
    <InlineAlert
      className="mb-4"
      title="How people join"
      actions={
        <Button size="sm" variant="ghost" aria-expanded={!hidden} aria-label={`${hidden ? "Show" : "Hide"} how people join`} onClick={() => setHidden(!hidden)}>
          {hidden ? "Show" : "Hide"}
        </Button>
      }
    >
      {hidden ? null : (
        <>
          <p>
            Invite people, whether or not they already have an account: they join when they accept. Adding an account directly, or
            creating one with a temporary password, is only for installation operators and for addresses in a{" "}
            <Link to="/t/$tid/sso" params={{ tid }} className="underline">
              domain this organisation has verified
            </Link>
            , and is not done in this portal.
          </p>
          {open !== undefined ? (
            <p className="mt-1">
              <Link to="/t/$tid/invitations" params={{ tid }} className="underline">
                Sign-up links
              </Link>
              {open ? `: ${open} open, each lets whoever holds it join as a member.` : ": none open."}
            </p>
          ) : null}
        </>
      )}
    </InlineAlert>
  );
}
