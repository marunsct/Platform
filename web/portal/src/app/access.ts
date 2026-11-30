// SPDX-License-Identifier: Apache-2.0
import type { Me } from "../lib/types";

/**
 * Whether the person may create an organisation: what maturad says (can_create_tenant), or, from a maturad that does
 * not say, whether the installation lets anyone (tenant_signup).
 */
export function canCreateTenant(me: Me | undefined): boolean {
  if (!me) return false;
  return me.can_create_tenant ?? me.tenant_signup === "open";
}
