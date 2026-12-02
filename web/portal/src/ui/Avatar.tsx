// SPDX-License-Identifier: Apache-2.0
// Who is who at a glance: a person is a circle of initials, an organisation a rounded square (its seal), each in one
// of eight identity colours chosen from its id.
import type { ReactNode } from "react";
import { cx } from "./cx";

export const IDENTITY_COLOURS = 8;

/** The identity class of an id: always the same one for the same id (FNV-1a). */
export function identityClass(id: string): string {
  let hash = 0x811c9dc5;
  for (let i = 0; i < id.length; i++) hash = Math.imul(hash ^ id.charCodeAt(i), 0x01000193) >>> 0;
  return `identity-${hash % IDENTITY_COLOURS}`;
}

export type IdentitySize = "sm" | "md" | "lg";
const sizes: Record<IdentitySize, string> = { sm: "size-5 text-[0.625rem]", md: "size-7 text-caption", lg: "size-10 text-body" };

const initials = (name: string, count: number) =>
  name
    .split(/[\s@.]+/)
    .filter(Boolean)
    .slice(0, count)
    .map((p) => String.fromCodePoint(p.codePointAt(0)!).toUpperCase())
    .join("") || "?";

interface IdentityProps {
  name: string;
  /** What the colour is chosen from; the name when there is no id. */
  id?: string;
  size?: IdentitySize;
  className?: string;
}

/** A person. Decoration beside their name, so hidden from screen readers. */
export function Avatar({ name, id, size = "md", className }: IdentityProps) {
  return (
    <span aria-hidden className={cx("inline-flex shrink-0 items-center justify-center rounded-full font-medium select-none", identityClass(id || name), sizes[size], className)}>
      {initials(name, 2)}
    </span>
  );
}

/** An organisation, or an app. children replaces its initial, as the server glyph of "Installation" does. */
export function Seal({ name, id, size = "md", className, children }: IdentityProps & { children?: ReactNode }) {
  return (
    <span aria-hidden className={cx("inline-flex shrink-0 items-center justify-center rounded-sm font-semibold select-none [&_svg]:size-3.5", identityClass(id || name), sizes[size], className)}>
      {children ?? initials(name, 1)}
    </span>
  );
}
