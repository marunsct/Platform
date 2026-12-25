// SPDX-License-Identifier: Apache-2.0
// An organisation's address name (slug): suggested from its name, and the rule maturad holds it to (internal/ids).
import { ApiError } from "./api";
import { errorText } from "./errors";
import { space, t } from "../i18n";

export function slugify(name: string): string {
  return name
    .toLowerCase()
    .normalize("NFKD")
    .replace(/[\u0300-\u036f]/g, "")
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+/, "")
    .slice(0, 40)
    .replace(/-+$/, "");
}

export const SLUG_RULE = "3 to 40 lower-case letters, digits or hyphens.";

/** A hyphen is neither first nor last. */
export const validSlug = (s: string) => /^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$/.test(s);

/** Why an organisation was not created: its address name may be another's already. */
export function creationError(err: unknown): string {
  if (err instanceof ApiError && err.status === 422 && /slug .*reserved/.test(err.detail)) return t("This address name is reserved for the product. Choose another.") + space + t(SLUG_RULE);
  return err instanceof ApiError && err.status === 409 && /slug/.test(err.detail) ? t("This address name is taken. Choose another.") : errorText(err);
}
