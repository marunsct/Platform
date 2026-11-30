// SPDX-License-Identifier: Apache-2.0
// docs/assistant/screens.json is what the in-product assistant knows of the portal's pages: it lists exactly the
// router's pages.
import { describe, expect, it } from "vitest";
import raw from "../../../../docs/assistant/screens.json?raw";
import { pagePath } from "./nav";
import { makeRouter } from "./router";

interface Route {
  fullPath: string;
  children?: unknown;
}

/** The addresses that show a page: every route without routes under it, the root aside. */
function pages(): string[] {
  const all = Object.values(makeRouter().routesById as unknown as Record<string, Route & { id: string }>);
  return all.filter((r) => r.id !== "__root__" && !(r.children && Object.keys(r.children).length)).map((r) => pagePath(r.fullPath));
}

describe("docs/assistant/screens.json", () => {
  it("lists exactly the router's pages", () => {
    const listed = (JSON.parse(raw) as { screens: { path: string }[] }).screens.map((s) => s.path);
    expect(listed).toEqual([...new Set(listed)]);
    expect([...listed].sort()).toEqual(pages().sort());
  });
});
