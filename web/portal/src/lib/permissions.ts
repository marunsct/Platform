// SPDX-License-Identifier: Apache-2.0
// What the signed-in user may see and do in one organisation. The server enforces this (spec §5.3); the portal
// mirrors it so that it does not offer pages and controls that can only be refused.
import type { TenantRole } from "./types";

export type EffectiveRole = TenantRole | "operator";

export interface Permissions {
  /** Open the admin pages: invitations, agents, single sign-on, directory sync and the audit log. */
  canView: boolean;
  /** Change things in the organisation. */
  canManage: boolean;
  /** Owner-only actions: the identity provider, SCIM tokens, making or unmaking owners. */
  isOwner: boolean;
  /** Change the organisation record itself (its name). */
  canEditTenant: boolean;
}

/**
 * role is "operator" for an installation operator who is not a member: such a person may open the admin pages
 * (the server answers only with support access the organisation approved) but change nothing in them. An operator
 * who is a member acts as that member. Either way an operator may change the organisation record.
 */
export function permissions(role: EffectiveRole | undefined, operator = false): Permissions {
  const canManage = role === "owner" || role === "admin";
  return {
    canView: canManage || role === "operator",
    canManage,
    isOwner: role === "owner",
    canEditTenant: canManage || operator || role === "operator",
  };
}
