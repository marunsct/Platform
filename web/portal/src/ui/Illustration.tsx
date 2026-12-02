// SPDX-License-Identifier: Apache-2.0
// Small line drawings for empty states, drawn in the text colour.
import { cx } from "./cx";

export type IllustrationKind = "people" | "key" | "list" | "plug";

const drawings: Record<IllustrationKind, string[]> = {
  people: [
    "M38 22a9 9 0 1 1-18 0 9 9 0 0 1 18 0Z",
    "M12 52c1-10 8-15 17-15s16 5 17 15",
    "M63 26a7 7 0 1 1-14 0 7 7 0 0 1 14 0Z",
    "M52 39c9-1 15 4 16 13",
  ],
  key: ["M36 32a13 13 0 1 1-26 0 13 13 0 0 1 26 0Z", "M23 32h.01", "M36 32h34", "M58 32v10", "M68 32v7"],
  list: ["M16 10h48a4 4 0 0 1 4 4v36a4 4 0 0 1-4 4H16a4 4 0 0 1-4-4V14a4 4 0 0 1 4-4Z", "M22 22h.01", "M30 22h28", "M22 32h.01", "M30 32h28", "M22 42h.01", "M30 42h18"],
  plug: ["M6 46h10c8 0 4-14 14-14h4", "M34 22h8a10 10 0 0 1 0 20h-8Z", "M52 27h12", "M52 37h12", "M72 20v24"],
};

export function Illustration({ kind, className }: { kind: IllustrationKind; className?: string }) {
  return (
    <svg data-illustration={kind} aria-hidden viewBox="0 0 80 64" className={cx("h-16 w-20", className)} fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      {drawings[kind].map((d) => (
        <path key={d} d={d} />
      ))}
    </svg>
  );
}
