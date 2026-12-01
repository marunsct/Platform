// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from "vitest";
import { filled } from "./chat";

describe("a form's values as they are sent", () => {
  it("leave out what is empty, which the server reads as empty", () => {
    expect(filled({ email: "a@example.test", label: "", note: undefined, none: null, many: [], max_uses: 0, notify: false })).toEqual({ email: "a@example.test", max_uses: 0, notify: false });
  });

  it("leave out a pairs row on which nothing was chosen, which the server would refuse", () => {
    expect(filled({ app_roles: [{ value: "notes", then: "editor" }, { value: "", then: "" }] })).toEqual({ app_roles: [{ value: "notes", then: "editor" }] });
    expect(filled({ app_roles: [{ value: "", then: "" }] })).toEqual({});
  });
});
