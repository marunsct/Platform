// SPDX-License-Identifier: Apache-2.0
// Runs `matura-conformance signin` against an app: MATURA_CONFORMANCE_BIN, or bin/matura-conformance of this repository.
import { spawn } from "node:child_process";
import { existsSync } from "node:fs";
import { fileURLToPath } from "node:url";

export const checker = process.env.MATURA_CONFORMANCE_BIN || fileURLToPath(new URL("../../../bin/matura-conformance", import.meta.url));
/** Why the check is skipped, or false. In CI it is not: there the test fails. */
export const missing = process.env.CI !== "true" && !process.env.MATURA_CONFORMANCE_BIN && !existsSync(checker) && "matura-conformance is not built";

/** `start` gets the settings the checker prints and starts the app with them. Returns what the checker said. */
export async function check(app, clientId, start) {
  const run = spawn(checker, ["signin", "--app", app, "--issuer-addr", "127.0.0.1:0", "--client-id", clientId, "--wait", "60s",
    "--page", "/notes", "--forbidden", "/admin", "--step-up", "/admin", "--api", "/api/notes"], { stdio: ["ignore", "pipe", "inherit"] });
  let said = "";
  let started;
  for await (const chunk of run.stdout) {
    said += chunk;
    const line = /^.*MATURA_ISSUER=.*\n/m.exec(said);
    if (line && !started) {
      started = start(Object.fromEntries(line[0].trim().split(/\s+/).filter((s) => s.includes("=")).map((s) => s.split(/=(.*)/s, 2))));
    }
  }
  await started;
  return said;
}
