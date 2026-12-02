// SPDX-License-Identifier: Apache-2.0
// "How access to apps works has changed" (docs/review/2026-11-30-portals-roles-linking.md §2.5): shown on the
// Overview to owners and admins while the organisation has roles of the earlier rules to look at.
import type { TenantAccess } from "../lib/types";

/** True until what the earlier rules gave was revoked, or an owner or admin chose to keep it all. */
export function accessNoticeDue(access: TenantAccess | undefined): boolean {
  return !!access?.changed_at && !access.reviewed_at && access.to_review > 0;
}
