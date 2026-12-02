// SPDX-License-Identifier: Apache-2.0
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "../lib/api";
import { useApp } from "./context";
import { keys } from "./queries";

/** The organisation's identity provider connection; null while there is none. */
export function useConnection(tid: string) {
  const { ep } = useApp();
  return useQuery({
    queryKey: keys.sso(tid),
    queryFn: async () => {
      try {
        return await ep.sso(tid);
      } catch (e) {
        if (e instanceof ApiError && e.notFound) return null;
        throw e;
      }
    },
  });
}
