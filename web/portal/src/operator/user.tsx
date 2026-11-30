// SPDX-License-Identifier: Apache-2.0
import type { User } from "../lib/types";
import { Badge, StatusBadge } from "../ui";

/** What to call an account: erased ones have neither name nor address left. */
export function userName(u: Pick<User, "id" | "email" | "display_name" | "status">): string {
  return u.display_name || u.email || (u.status === "deleted" ? "deleted user" : u.id.slice(0, 8));
}

export function UserBadges({ user: u }: { user: User }) {
  return (
    <>
      <StatusBadge kind="user" status={u.status} />
      {u.kind === "human" ? null : <Badge>{u.kind === "agent" ? "agent" : "service account"}</Badge>}
    </>
  );
}
