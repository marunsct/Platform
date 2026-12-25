// SPDX-License-Identifier: Apache-2.0
// How an app keeps organisations apart (docs/guide/isolation-levels.md): the level, its dated evidence and what it does
// not cover. The words come from maturad, which computes the level; this only shows them. A level is never shown
// without its line, and what it does not cover is always listed; an app that declared nothing has no level to cover it.
import { ShieldAlert, ShieldCheck, ShieldQuestion } from "lucide-react";
import type { IntegrationInfo, IsolationLevelName, IsolationPublic } from "../lib/types";
import { Badge, type Tone } from "../ui";

const tones: Record<IsolationLevelName, Tone> = {
  not_declared: "neutral",
  door_only: "warning",
  verified_by_probes: "accent",
  database_enforced: "success",
  separate_storage: "success",
};

export const isolationTone = (level: IsolationLevelName): Tone => tones[level] ?? "neutral";

/** The level's name as a badge: an icon and its words, so that the level is never colour alone. */
export function IsolationBadge({ level, label }: { level: IsolationLevelName; label: string }) {
  const Icon = level === "not_declared" ? ShieldQuestion : level === "door_only" ? ShieldAlert : ShieldCheck;
  return (
    <Badge tone={isolationTone(level)} icon={<Icon aria-hidden />}>
      {label}
    </Badge>
  );
}

/** What an organisation's admins read about one app. */
export function IsolationPanel({ appName, iso }: { appName: string; iso: IsolationPublic }) {
  return (
    <section aria-label={`How ${appName} keeps organisations apart`} className="flex flex-col gap-2">
      <h3 className="text-small font-medium text-fg">How {appName} keeps organisations apart</h3>
      <p>
        <IsolationBadge level={iso.level} label={iso.label} />
      </p>
      <p>{iso.line}</p>
      {iso.notes.length ? (
        <ul aria-label="Evidence that does not count" className="flex list-disc flex-col gap-0.5 pl-5">
          {iso.notes.map((n) => (
            <li key={n}>{n}</li>
          ))}
        </ul>
      ) : null}
      {iso.level !== "not_declared" ? (
        <div>
          <p className="font-medium text-fg">Not covered by this level</p>
          <ul aria-label="Not covered by this level" className="flex list-disc flex-col gap-0.5 pl-5">
            {iso.not_covered.map((n) => (
              <li key={n}>{n}</li>
            ))}
          </ul>
        </div>
      ) : null}
    </section>
  );
}

/** How the app says it joins Matura, in the words maturad gives. It is the app's own statement and never raises the level. */
export function IntegrationPanel({ appName, info }: { appName: string; info: IntegrationInfo }) {
  return (
    <section aria-label={`How ${appName} joins Matura`} className="flex flex-col gap-1">
      <h3 className="text-small font-medium text-fg">How {appName} joins Matura</h3>
      <p>
        <Badge tone={info.door_only ? "warning" : "neutral"}>{info.label}</Badge>
      </p>
      <p>{info.line}</p>
      <p>{info.caveat}</p>
    </section>
  );
}
