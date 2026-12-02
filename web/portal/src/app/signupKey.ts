// SPDX-License-Identifier: Apache-2.0
/** The query of an organisation's sign-up links (apart from SignupLinks.tsx, which loads lazily). */
export const signupLinksKey = (tid: string) => ["tenant", tid, "signup-links"] as const;
