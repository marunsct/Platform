// SPDX-License-Identifier: Apache-2.0
/** Runs when the server starts: it stops there when a setting is missing or unsafe, not at the first visit. */
export async function register(): Promise<void> {
  if (process.env.NEXT_RUNTIME === "nodejs") {
    await import("./lib/sign-in").catch((err: Error) => {
      console.error(err.message);
      process.exit(1);
    });
  }
}
