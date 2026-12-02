// SPDX-License-Identifier: Apache-2.0
// What follows a page's name in the browser tab (§5.3): "<page> · <organisation or Installation> · <product>". The
// shell provides it to PageHeader through DocumentTitleContext.
import { useMemo } from "react";

export const PRODUCT = "Matura";

export function useTitleParts(product: string | undefined, scope: string | undefined): readonly string[] {
  return useMemo(() => (scope ? [scope, product || PRODUCT] : [product || PRODUCT]), [product, scope]);
}
