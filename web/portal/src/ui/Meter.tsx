// SPDX-License-Identifier: Apache-2.0
// How much of a limit is used, as words and a bar.
import { cx } from "./cx";
import { t } from "../i18n";

export function Meter({ label, used, limit, unit, className }: { label: string; used: number; limit: number | null | undefined; unit?: string; className?: string }) {
  const limited = limit !== null && limit !== undefined;
  const full = limited && used >= limit;
  const amount = (n: number) => `${n.toLocaleString()}${unit ? ` ${unit}` : ""}`;
  const words = !limited ? t("{used}, no limit", { used: amount(used) }) : t(full ? "{used} of {limit}, at the limit" : "{used} of {limit}", { used: used.toLocaleString(), limit: amount(limit) });
  const part = limited ? (limit > 0 ? Math.min(1, used / limit) : 1) : 0;
  return (
    <div className={cx("flex flex-col gap-1.5", className)}>
      <div className="flex items-baseline justify-between gap-3">
        <span className="text-small font-medium text-fg">{label}</span>
        <span className={cx("tabular text-small", full ? "font-medium text-warning" : "text-fg-muted")}>{words}</span>
      </div>
      {limited ? (
        <div role="meter" aria-label={label} aria-valuemin={0} aria-valuemax={limit} aria-valuenow={Math.min(used, limit)} aria-valuetext={words}>
          <svg aria-hidden className="block h-1.5 w-full overflow-hidden rounded-full bg-bg-muted">
            <rect height="100%" width={`${part * 100}%`} className={full ? "fill-warning" : "fill-accent"} />
          </svg>
        </div>
      ) : null}
    </div>
  );
}
