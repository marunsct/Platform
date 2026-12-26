// SPDX-License-Identifier: Apache-2.0
import { useQuery } from "@tanstack/react-query";
import { useApp } from "./context";
import { queries } from "./queries";

/** The name of the app with an address name, which stands in for it until the apps are read or when it is gone. */
export function useAppName(): (slug: string) => string {
  const { ep } = useApp();
  const { data } = useQuery(queries.apps(ep));
  return (slug) => data?.find((a) => a.slug === slug)?.name ?? slug;
}
