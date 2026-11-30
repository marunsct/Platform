// SPDX-License-Identifier: Apache-2.0
// The browser tab's title: "<page> · <organisation or Installation> · <product>". The shell provides what follows the
// page's name; without a provider the title is left alone.
import { createContext, useContext, useEffect } from "react";

export const DocumentTitleContext = createContext<readonly string[] | null>(null);

export function useDocumentTitle(page: string | undefined) {
  const rest = useContext(DocumentTitleContext);
  const title = rest && page ? [page, ...rest].filter(Boolean).join(" · ") : null;
  useEffect(() => {
    if (!title) return;
    const before = document.title;
    document.title = title;
    return () => {
      document.title = before;
    };
  }, [title]);
}
