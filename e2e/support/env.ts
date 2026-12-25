// SPDX-License-Identifier: Apache-2.0
// Where the stack under test is. The defaults are scripts/e2e.sh's, not the development stack's.
const env = (name: string, fallback: string) => process.env[name] ?? fallback;

export const MATURA = env("MATURA_E2E_MATURAD", "http://localhost:27001");
export const KEYCLOAK = env("MATURA_E2E_KEYCLOAK", "http://localhost:27002");
export const MAILPIT = env("MATURA_E2E_MAILPIT", "http://localhost:27003");
export const MOCKIDP = env("MATURA_E2E_MOCKIDP", "http://localhost:27005");
/** The mock identity provider with a pick list, for SAML. */
export const SAMLIDP = env("MATURA_E2E_SAMLIDP", "http://localhost:27006");
/** The sample app's pages (e2e/fixtures/notes_web.py), which scripts/e2e.sh starts; empty when it is not running. */
export const NOTES = env("MATURA_E2E_NOTES", "");
export const REALM = `${KEYCLOAK}/realms/matura`;
/** Runs psql on maturad's database; only the single sign-on test needs it (to mark a domain verified). */
export const PSQL = env("MATURA_E2E_PSQL", "");
export const PASSWORD = "E2e-correct-horse-battery";
