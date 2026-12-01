// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from "vitest";
import raw from "../../../../docs/assistant/screens.json?raw";
import { SUGGESTIONS, suggestionsFor, TASKS } from "./suggestions";

describe("suggestions", () => {
  const screens = (JSON.parse(raw) as { screens: { path: string; suggestions: string[] }[] }).screens;

  it("are those of docs/assistant/screens.json for the organisation's pages, tasks first", () => {
    const flat = Object.entries(SUGGESTIONS).map(([path, s]) => [path, [...s.tasks.map((t) => TASKS[t].label), ...s.questions]]);
    expect(Object.fromEntries(flat)).toEqual(Object.fromEntries(screens.filter((s) => s.path.startsWith("/t/$tid")).map((s) => [s.path, s.suggestions])));
  });

  it("ask in questions only", () => {
    expect(Object.values(SUGGESTIONS).flatMap((s) => s.questions).filter((q) => !q.endsWith("?"))).toEqual([]);
  });

  it("offer four of the five tasks, the page's own first", () => {
    expect(suggestionsFor("/t/$tid/apps", true, "all").tasks).toEqual(["grant_app_role", "invite_member", "give_collection", "create_signup_link"]);
    expect(suggestionsFor("/t/$tid/workspaces", true, "all").tasks).toEqual(["create_workspace", "invite_member", "grant_app_role", "give_collection"]);
    expect(suggestionsFor("/t/$tid/collections/$id", true, "all").tasks[0]).toBe("give_collection");
    expect(suggestionsFor("/t/$tid/members", true, undefined).tasks).toHaveLength(4);
  });

  it("offer changes only to those who may make them", () => {
    for (const [manager, level] of [[false, "all"], [true, "read"], [true, "answers"]] as const) {
      expect(suggestionsFor("/t/$tid/members", manager, level).tasks).toEqual([]);
    }
  });

  it("ask up to three of the page's questions, then what can be done here", () => {
    expect(suggestionsFor("/t/$tid/audit", false, "all").questions).toEqual(["What changed recently?", "How do I export the audit log?", "How do I stream audit events to our SIEM?", "What can I do here?"]);
    expect(suggestionsFor("/elsewhere", false, "all").questions.at(-1)).toBe("What can I do here?");
  });
});
