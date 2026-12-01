// SPDX-License-Identifier: Apache-2.0
// An organisation's branding as its portal shows it (docs/review/2026-11-30-portals-roles-linking.md §1.2), and the
// reads of the Portal API. Everything shown is checked here again: the server refuses anything else when it is set.
import { queryOptions } from "@tanstack/react-query";
import type { Endpoints } from "../lib/endpoints";

/** Every read of the Portal API is under this key: a change of the settings reads them all again. */
export const PORTAL_KEY = ["portal"] as const;

export const portalQueries = {
  info: (ep: Endpoints, org: string) => queryOptions({ queryKey: [...PORTAL_KEY, org], queryFn: () => ep.portal(org) }),
  // the apps follow role changes: read again whenever the page is
  apps: (ep: Endpoints, org: string) => queryOptions({ queryKey: [...PORTAL_KEY, org, "apps"], queryFn: () => ep.portalApps(org), staleTime: 0 }),
};

/** The logo, only as a data: image of the three kinds, which is shown in an <img> and nowhere else. */
export function logoSource(logo: string | null | undefined): string | undefined {
  return logo && /^data:image\/(png|svg\+xml|webp);base64,[a-z0-9+/=]+$/i.test(logo) ? logo : undefined;
}

export const HEX_COLOUR = /^#[0-9a-f]{6}$/i;

/** The accent colour, only as six hex digits. */
export function accentColour(accent: string | null | undefined): string | undefined {
  return accent && HEX_COLOUR.test(accent) ? accent : undefined;
}

/** The support link, only as an https: or mailto: address. */
export function supportAddress(url: string | null | undefined): string | undefined {
  return url && /^(https:\/\/|mailto:)/i.test(url) ? url : undefined;
}
