// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import { cx } from "./cx";

/** A key to press. */
export function Kbd({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <kbd className={cx("inline-flex h-5 min-w-5 items-center justify-center rounded-sm border border-border bg-bg-subtle px-1 font-sans text-caption text-fg-muted", className)}>
      {children}
    </kbd>
  );
}
