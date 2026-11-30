// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from "vitest";
import raw from "../../../../docs/assistant/screens.json?raw";
import { SUGGESTIONS, suggestionsFor } from "./suggestions";

describe("suggestions", () => {
  const screens = (JSON.parse(raw) as { screens: { path: string; suggestions: string[] }[] }).screens;

  it("are those of docs/assistant/screens.json for the organisation's pages", () => {
    expect(SUGGESTIONS).toEqual(Object.fromEntries(screens.filter((s) => s.path.startsWith("/t/$tid")).map((s) => [s.path, s.suggestions])));
  });

  it("offer changes only to those who may make them", () => {
    expect(suggestionsFor("/t/$tid/members", true, "all")).toContain("Invite someone");
    for (const [manager, level] of [[false, "all"], [true, "read"], [true, "answers"]] as const) {
      const offered = suggestionsFor("/t/$tid/members", manager, level);
      expect(offered).not.toContain("Invite someone");
      expect(offered.length).toBeGreaterThanOrEqual(3);
      expect(offered.every((s) => s.endsWith("?"))).toBe(true);
    }
  });
});
