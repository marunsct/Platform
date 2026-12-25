// SPDX-License-Identifier: Apache-2.0
// Registers the five apps of examples/ as their READMEs say, with `matura app apply`, by an operator who has signed in.
import { spawnSync } from "node:child_process";
import { expect, test as setup } from "@playwright/test";
import { keycloakAdmin } from "../support/api";
import { MATURA } from "../support/env";
import { person, TOKEN_LIFE, WEB } from "../support/examples";
import { enrolSecondFactor } from "../support/portal";

setup("an operator registers the examples", async ({ browser }) => {
  setup.setTimeout(120_000);
  const { token } = await person(browser, "Olga", enrolSecondFactor, true);
  const files = ["fastapi", "go", "mcp", "nextjs", "express"].map((name) => new URL(`../.cache/examples/${name}.yaml`, import.meta.url).pathname);
  const { status, stdout, stderr } = spawnSync(process.env.MATURA_E2E_CLI ?? "matura", ["app", "apply", ...files], {
    env: { ...process.env, MATURA_URL: MATURA, MATURA_TOKEN: token }, encoding: "utf8",
  });
  expect(status, `${stdout}${stderr}`).toBe(0);
  const kc = await keycloakAdmin();
  for (const app of WEB) await kc.setTokenLife(app.slug, TOKEN_LIFE);
});
