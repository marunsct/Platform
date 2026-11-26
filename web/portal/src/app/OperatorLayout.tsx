// SPDX-License-Identifier: Apache-2.0
import { Outlet } from "@tanstack/react-router";
import { useMe } from "./queries";
import { SecondFactorNeeded } from "./SecondFactor";
import { LoadingRows } from "./states";
import { NotFoundPage } from "../pages/NotFound";

/**
 * The guard of the operator area (/operator). It is a view, not a security boundary: the server refuses /admin/v1 to
 * everyone without the operator role. Anyone else is told that there is no such page.
 */
export function OperatorLayout() {
  const me = useMe();
  if (me.isPending) return <LoadingRows />;
  if (me.data?.operator) return <Outlet />;
  return me.data?.operator_second_factor_required ? <SecondFactorNeeded /> : <NotFoundPage />;
}
