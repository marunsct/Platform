// What the signed-in user may see and do in one organisation. The server enforces this (spec §5.3); the portal
// mirrors it so that it does not offer pages and controls that can only be refused.
import type { TenantRole } from "./types";

export type EffectiveRole = TenantRole | "operator";

export interface Permissions {
  /** Open the admin pages: invitations, agents, single sign-on, directory sync and the audit log. */
  canView: boolean;
  /** Change things in the organisation. */
  canManage: boolean;
  /** Owner-only actions: SCIM tokens, making or unmaking owners. */
  isOwner: boolean;
}

export function permissions(role: EffectiveRole | undefined): Permissions {
  const canManage = role === "owner" || role === "admin" || role === "operator";
  return { canView: canManage, canManage, isOwner: role === "owner" || role === "operator" };
}
