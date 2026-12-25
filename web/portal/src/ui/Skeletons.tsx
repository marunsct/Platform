// SPDX-License-Identifier: Apache-2.0
// What stands in for content that is loading, shaped like it, so that nothing moves when it arrives. Each is marked
// aria-busy and pulses: the end-to-end tests wait for both to be gone.
import type { ReactNode } from "react";
import { cx } from "./cx";
import { Skeleton } from "./Spinner";
import { Table, Td, Th, THead, Tr } from "./Table";
import { t } from "../i18n";

function Busy({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <div role="group" aria-busy="true" aria-label={t("Loading")} className={className}>
      {children}
    </div>
  );
}

const widths = ["w-2/3", "w-1/2", "w-3/4", "w-2/5"];

export function TableSkeleton({ columns, rows = 4 }: { columns: number | ReactNode[]; rows?: number }) {
  const heads = typeof columns === "number" ? Array.from({ length: columns }, () => null) : columns;
  return (
    <Busy>
      <Table>
        <THead>
          <tr>
            {heads.map((h, i) => (
              <Th key={i}>{h ?? <Skeleton className="h-3 w-16" />}</Th>
            ))}
          </tr>
        </THead>
        <tbody>
          {Array.from({ length: rows }, (_, r) => (
            <Tr key={r}>
              {heads.map((_, c) => (
                <Td key={c}>
                  <Skeleton className={cx("h-3.5", widths[(r + c) % widths.length])} />
                </Td>
              ))}
            </Tr>
          ))}
        </tbody>
      </Table>
    </Busy>
  );
}

export function CardSkeleton({ count = 1, className }: { count?: number; className?: string }) {
  return (
    <Busy className={cx("grid gap-3", className)}>
      {Array.from({ length: count }, (_, i) => (
        <div key={i} className="flex flex-col gap-3 rounded-md border border-border bg-bg-elevated p-4">
          <Skeleton className="h-4 w-1/3" />
          <Skeleton className="h-3.5 w-2/3" />
          <Skeleton className="h-3.5 w-1/2" />
        </div>
      ))}
    </Busy>
  );
}

export function FormSkeleton({ fields = 3 }: { fields?: number }) {
  return (
    <Busy className="flex max-w-form flex-col gap-4">
      {Array.from({ length: fields }, (_, i) => (
        <div key={i} className="flex flex-col gap-1.5">
          <Skeleton className="h-3 w-24" />
          <Skeleton className="h-(--control-h) w-full" />
        </div>
      ))}
      <Skeleton className="h-(--control-h) w-28" />
    </Busy>
  );
}

export function HeaderSkeleton() {
  return (
    <Busy className="mb-6 flex flex-col gap-2">
      <Skeleton className="h-7 w-48" />
      <Skeleton className="h-4 w-72 max-w-full" />
    </Busy>
  );
}
