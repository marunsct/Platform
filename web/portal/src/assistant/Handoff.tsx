// SPDX-License-Identifier: Apache-2.0
// "Done on a page": why it is done there, the button that opens it, and what the assistant gathered: filled into the
// page's form where the page takes it from the link, and otherwise each with a copy button.
import { ExternalLink } from "lucide-react";
import { portalPath, webAddress } from "./links";
import type { Handoff as Said } from "./types";
import { prefill, type PrefillKind } from "../lib/prefill";
import { InlineAlert } from "../ui/Alert";
import { Button } from "../ui/Button";
import { Card } from "../ui/Card";
import { CopyField } from "../ui/Copy";

const WHY = {
  secret: "This needs a secret typed in, so it is done on the page, not here.",
  operator: "Only an operator can do this.",
  level: "The assistant may not propose this here.",
  class: "This is done on its page.",
};

/** The dialog or form of a page that takes values from its link, and how the link opens it. */
function target(path: string, fields: Record<string, string>): { kind?: PrefillKind; open?: Record<string, boolean> } {
  if (path.endsWith("/sso")) return { kind: "sso", open: { connect: true } };
  if (!path.endsWith("/invitations")) return {};
  // the invitations page holds two dialogs: what was gathered says which is meant
  const link = !("email" in fields) && Object.keys(prefill("signup", fields).values).length > 0;
  return link ? { kind: "signup", open: { signup: true } } : { kind: "invite", open: { invite: true } };
}

const human = (name: string) => {
  const words = name.replace(/[_.]+/g, " ").trim();
  return words.charAt(0).toUpperCase() + words.slice(1);
};

/** tainted: the conversation read the organisation's data, so the server sent no values. */
type Props = Said & { tainted?: boolean };

export function Handoff({ handoff: h, tid, go }: { handoff: Props; tid: string; go: (path: string, search?: object) => void }) {
  // a page address with something left to fill in leads to the list above it
  const path = h.kind === "page" ? portalPath((h.page ?? "").replace(/\/\$.*$/, ""), tid) : null;
  const fields = h.fields ?? {};
  const { kind, open } = path ? target(path, fields) : {};
  // an older server does not say whether the page takes them
  const filled = kind && h.prefill !== false ? prefill(kind, fields) : undefined;
  const rest = Object.entries(fields).filter(([name]) => !filled?.taken.includes(name));
  return (
    <Card role="group" aria-label={`Done on a page: ${h.label}`} className="flex flex-col items-start gap-2 p-3">
      <p className="text-caption font-medium text-fg-muted">Done on a page</p>
      {h.why ? <p>{WHY[h.why]}</p> : null}
      {h.tainted ? (
        <InlineAlert tone="warning">
          This suggestion came after reading content from your organisation's data, so nothing is filled in for you. Check that it is what you asked for.
        </InlineAlert>
      ) : null}
      {path ? (
        <Button size="sm" variant="primary" onClick={() => go(path, open ? { ...open, ...filled?.values } : undefined)}>
          Open {h.label}
        </Button>
      ) : h.kind === "app" && webAddress(h.url) ? (
        <a href={h.url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-accent-text underline">
          {h.label}
          <ExternalLink aria-hidden className="size-3.5" />
        </a>
      ) : null}
      {filled?.labels.length ? <p className="text-small break-words text-fg-muted">Filled in for you: {filled.labels.join(", ")}</p> : null}
      {rest.length ? (
        <div className="flex w-full flex-col gap-2">
          {rest.map(([name, value]) => (
            <CopyField key={name} label={human(name)} value={value} mono={false} copyLabel={`Copy ${human(name)}`} />
          ))}
        </div>
      ) : null}
    </Card>
  );
}
