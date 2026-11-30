// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import { Button, type ButtonProps } from "./Button";
import { cx } from "./cx";
import { Tooltip } from "./Tooltip";
import type { Placement } from "./floating";

export interface IconButtonProps extends Omit<ButtonProps, "icon" | "children" | "aria-label"> {
  /** What the button does: its accessible name and its tooltip. */
  label: string;
  children: ReactNode;
  /** False where a tooltip would be in the way. */
  tooltip?: boolean;
  placement?: Placement;
}

/** A square button that shows an icon only. */
export function IconButton({ label, children, tooltip = true, placement, variant = "ghost", size = "md", className, ...rest }: IconButtonProps) {
  const button = (
    <Button
      variant={variant}
      size={size}
      aria-label={label}
      // important: the size's own padding would otherwise win, and squeeze the icon
      className={cx("px-0!", size === "sm" ? "w-(--control-h-sm)" : "w-(--control-h)", className)}
      icon={children}
      {...rest}
    />
  );
  return tooltip ? (
    <Tooltip label={label} describes={false} placement={placement}>
      {button}
    </Tooltip>
  ) : (
    button
  );
}
