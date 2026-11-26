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
  projects: [
    { name: "setup", testMatch: /seed\.setup\.ts/ },
    { name: "portal", testMatch: /\.spec\.ts/, dependencies: ["setup"] },
  ],
});
