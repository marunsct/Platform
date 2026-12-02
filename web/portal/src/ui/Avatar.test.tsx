// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Avatar, identityClass, IDENTITY_COLOURS, Seal } from "./Avatar";

describe("identity", () => {
  it("gives an id one of the eight colours, always the same, and spreads ids over all of them", () => {
    expect(identityClass("t1")).toBe(identityClass("t1"));
    const seen = new Set(Array.from({ length: 200 }, (_, i) => identityClass(`0b6e7f9a-${i}`)));
    expect(seen.size).toBe(IDENTITY_COLOURS);
    for (const c of seen) expect(c).toMatch(/^identity-[0-7]$/);
  });

  it("shows a person as a circle of two initials and an organisation as a square with one, both decoration", () => {
    const { container } = render(
      <>
        <Avatar name="ann smith" id="u1" />
        <Seal name="Acme Works" id="t1" />
        <Avatar name="" />
      </>,
    );
    const [person, seal, nobody] = [...container.children] as HTMLElement[];
    expect([person!.textContent, seal!.textContent, nobody!.textContent]).toEqual(["AS", "A", "?"]);
    expect(person!.className).toContain("rounded-full");
    expect(seal!.className).toContain("rounded-sm");
    for (const e of [person!, seal!]) expect(e.getAttribute("aria-hidden")).toBe("true");
    expect(person!.className).toContain(identityClass("u1"));
  });
});
