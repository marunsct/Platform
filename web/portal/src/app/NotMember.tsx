// SPDX-License-Identifier: Apache-2.0
// A link into an organisation that is not among the signed-in person's own: the same answer whether or not it exists.
import { useEffect } from "react";
import { Link } from "@tanstack/react-router";
import { useApp } from "./context";
import { useMe, useTenants } from "./queries";
import { Button, EmptyState } from "../ui";
import { t } from "../i18n";

export function NotMember() {
  const { auth } = useApp();
  const { refetch } = useTenants();
  const me = useMe().data;
  const who = me?.user.email || me?.user.display_name;
  // the list may be older than a membership just given: read it once more
  useEffect(() => void refetch(), [refetch]);
  return (
    <>
      <h1 className="sr-only">{t("Organisation")}</h1>
      <EmptyState
        illustration="key"
        size="page"
        title={t("Not a member of this organisation")}
        action={
          <div className="flex flex-wrap items-center justify-center gap-3">
            <Link to="/organisations" className="rounded-sm text-body text-accent-text hover:underline">
              {t("Choose an organisation")}
            </Link>
            <Button onClick={() => auth.signOut()}>{t("Sign in as someone else")}</Button>
          </div>
        }
      >
        {who ? t("You are signed in as {who} and are not a member of this organisation.", { who }) : t("You are signed in and are not a member of this organisation.")}
      </EmptyState>
    </>
  );
}
