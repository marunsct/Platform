// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from "vitest";
import { slugify, validSlug } from "./slug";

describe("an address name suggested from a name", () => {
  it.each([
    ["Acme Inc.", "acme-inc", true],
    ["Zoë & Söhne", "zoe-sohne", true],
    ["AI", "ai", false],
    ["株式会社", "", false],
    // the 40th character is a separator
    ["International Business Solutions Northxx America", "international-business-solutions-northxx", true],
  ])("%s", (name, slug, valid) => {
    expect(slugify(name)).toBe(slug);
    expect(validSlug(slug)).toBe(valid);
  });
});
