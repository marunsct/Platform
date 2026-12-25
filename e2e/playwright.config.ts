// SPDX-License-Identifier: Apache-2.0
// Browser tests of the portal against the Compose stack. scripts/e2e.sh starts the stack and runs them.
import { defineConfig, devices } from "@playwright/test";
import { MATURA } from "./support/env";

export default defineConfig({
  testDir: "./tests",
  fullyParallel: false,
  workers: 1, // one stack, shared state
  retries: 0,
  forbidOnly: !!process.env.CI,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : [["list"]],
  use: { ...devices["Desktop Chrome"], baseURL: MATURA, trace: "retain-on-failure", screenshot: "only-on-failure" },
  // the quick start is a stack of its own, with its own people (scripts/e2e.sh quickstart)
  projects: process.env.MATURA_E2E_QUICKSTART ? [{ name: "quickstart", testMatch: /quickstart\.spec\.ts/ }] : process.env.MATURA_E2E_EXAMPLES ? [
    // so are the apps of examples/ (scripts/e2e.sh examples)
    { name: "register", testMatch: /examples\.setup\.ts/ },
    { name: "examples", testMatch: /(examples|signin-kit-refresh)\.spec\.ts/, dependencies: ["register"] },
  ] : [
    { name: "setup", testMatch: /seed\.setup\.ts/ },
    // first, while the stack holds the seed only: accessibility of every route, and what loading them costs
    { name: "a11y", testMatch: /a11y\.spec\.ts/, dependencies: ["setup"] },
    { name: "perf", testMatch: /perf\.spec\.ts/, dependencies: ["setup"] },
    { name: "portal", testMatch: /\.spec\.ts/, testIgnore: /(a11y|perf|quickstart|examples|signin-kit-refresh)\.spec\.ts/, dependencies: ["setup"] },
  ],
});
