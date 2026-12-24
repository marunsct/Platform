// SPDX-License-Identifier: Apache-2.0
// The integration profiles an app can declare (ADR 0011, docs/guide/integration-profiles.md), in plain words, for the
// operator's pages, which have the manifest and not maturad's own wording. An organisation's pages show maturad's.
import type { IntegrationProfile } from "./types";

export const profileWords: Record<IntegrationProfile, { label: string; line: string; doorOnly: boolean }> = {
  gateway: { label: "Gateway", line: "Matura does not check this; your own proxy must: that only signed-in members who hold a role in the app reach it.", doorOnly: true },
  oidc: { label: "Standard sign-in", line: "The token names one organisation and the person's permissions in it.", doorOnly: true },
  directory: { label: "Standard sign-in with a people directory", line: "People and removals arrive within seconds, and the change feed repairs gaps.", doorOnly: true },
  placement: { label: "Standard sign-in, directory and separate storage", line: "Matura makes storage that only that organisation's credentials reach.", doorOnly: false },
};

/** The sentence that goes with a profile that guarantees who gets in, and nothing about the records inside. */
export const DOOR_ONLY = "Protected at the door only: keeping organisations' records apart inside the app is the app's own work.";
