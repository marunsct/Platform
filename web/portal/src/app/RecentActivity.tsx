// SPDX-License-Identifier: Apache-2.0
// The organisation's latest events in sentences, for its overview. A module of its own, loaded lazily: the sentences
// are heavier than the overview.
import type { AuditPage } from "../lib/types";
import { sentence } from "./auditSentences";
import { formatDateTime } from "./states";

export default function RecentActivity({ page }: { page: AuditPage }) {
  return (
    <ol className="divide-y divide-border">
      {page.items?.slice(0, 5).map((e) => (
        <li key={e.id} className="flex flex-col gap-0.5 px-4 py-2.5">
          <span className="text-small wrap-anywhere text-fg">{sentence(e, page.names)}</span>
          <time dateTime={e.time} className="text-caption font-normal text-fg-muted">
            {formatDateTime(e.time)}
          </time>
        </li>
      ))}
    </ol>
  );
}
