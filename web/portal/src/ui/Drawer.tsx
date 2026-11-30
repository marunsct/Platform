// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import { Dialog } from "./Dialog";

/**
 * A panel that slides in from an edge, as the navigation does on a phone. A modal dialog: the focus stays inside,
 * Escape and a click beside it close it. The caller closes it when something in it is followed.
 */
export function Drawer({ open, onClose, label, side = "left", children, className }: { open: boolean; onClose: () => void; label: string; side?: "left" | "right"; children: ReactNode; className?: string }) {
  return (
    <Dialog open={open} onClose={onClose} title={label} bare variant="drawer" side={side} className={className}>
      {/* scrolls as a whole when the window is short */}
      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto">{children}</div>
    </Dialog>
  );
}
