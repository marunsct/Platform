// SPDX-License-Identifier: Apache-2.0
// One line where people land, when an app waits for their approval of what an agent wants to do.
import { Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import type { Approval } from "../lib/types";
import { Banner } from "../ui";
import { useApp } from "./context";
import { t } from "../i18n";

/** slug: the organisation's portal the line is shown in, whose account page it then leads to. */
export function WaitingApprovals({ slug }: { slug?: string }) {
  const { ep } = useApp();
  const waiting = useQuery({
    queryKey: ["me", "approvals", "pending"],
    queryFn: async () => (await ep.client.get<{ items: Approval[] }>("/v1/me/approvals?state=pending")).items,
    refetchInterval: 60_000,
    retry: false,
  }).data;
  const first = waiting?.[0];
  if (!first) return null;
  const look = { search: { approval: first.id } as never, className: "font-medium text-accent-text underline" };
  return (
    <Banner tone="warning" label={t("Requests waiting for you")}>
      {waiting.length === 1 ? t("1 request is waiting for your answer.") : t("{n} requests are waiting for your answer.", { n: waiting.length })}{" "}
      {slug ? (
        <Link to="/o/$slug/account" params={{ slug }} {...look}>
          {t("Answer")}
        </Link>
      ) : (
        <Link to="/account" {...look}>
          {t("Answer")}
        </Link>
      )}
    </Banner>
  );
}
