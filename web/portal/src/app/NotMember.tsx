// SPDX-License-Identifier: Apache-2.0
// A link into an organisation that is not among the signed-in person's own: the same answer whether or not it exists.
import { useEffect } from "react";
import { Link } from "@tanstack/react-router";
import { Lock } from "lucide-react";
import { useApp } from "./context";
import { useMe, useTenants } from "./queries";
import { Button, EmptyState } from "../ui";

export function NotMember() {
  const { auth } = useApp();
  const { refetch } = useTenants();
  const me = useMe().data;
  const who = me?.user.email || me?.user.display_name;
  // the list may be older than a membership just given: read it once more
  useEffect(() => void refetch(), [refetch]);
  return (
    <>
      <h1 className="sr-only">Organisation</h1>
      <EmptyState
        icon={<Lock />}
        title="Not a member of this organisation"
        action={
          <div className="flex flex-wrap items-center justify-center gap-3">
            <Link to="/organisations" className="text-[13px] text-accent hover:underline">
              Choose an organisation
            </Link>
            <Button onClick={() => auth.signOut()}>Sign in as someone else</Button>
          </div>
        }
      >
        You are signed in{who ? ` as ${who}` : ""} and are not a member of this organisation.
      </EmptyState>
    </>
  );
}
