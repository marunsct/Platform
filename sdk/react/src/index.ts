// SPDX-License-Identifier: Apache-2.0
"use client";

export { MaturaError } from "./backend.js";
export type { CurrentOrganisation, Organisation, User } from "./backend.js";
export { MaturaProvider, useOrganisation, useUser } from "./provider.js";
export type { MaturaProviderProps, Status, SwitchOptions, UseOrganisation, UseUser } from "./provider.js";
export { OrganisationSwitcher, SignInButton, SignOutButton, SignedIn, SignedOut, UserMenu } from "./components.js";
export type { OrganisationSwitcherProps, SignInButtonProps, SignOutButtonProps, UserMenuProps } from "./components.js";
