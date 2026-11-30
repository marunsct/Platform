// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Table, Td, Th, THead, Tr } from "./Table";

describe("Table", () => {
  it("is a real table with column headers", () => {
    render(
      <Table label="Usage">
        <THead>
          <tr>
            <Th>Limit</Th>
          </tr>
        </THead>
        <tbody>
          <Tr>
            <Td>Members</Td>
          </Tr>
        </tbody>
      </Table>,
    );
    expect(screen.getByRole("table", { name: "Usage" })).not.toBeNull();
    expect(screen.getByRole("columnheader", { name: "Limit" }).getAttribute("scope")).toBe("col");
    expect(screen.getByRole("row", { name: "Members" })).not.toBeNull();
  });

  it("is in the Tab order only while it scrolls", () => {
    const wide = (scroll: number) => {
      Object.defineProperty(HTMLElement.prototype, "scrollWidth", { configurable: true, get: () => scroll });
      Object.defineProperty(HTMLElement.prototype, "clientWidth", { configurable: true, get: () => 300 });
      const { container, unmount } = render(
        <Table>
          <tbody />
        </Table>,
      );
      const at = container.firstElementChild!.getAttribute("tabindex");
      unmount();
      return at;
    };
    try {
      expect([wide(300), wide(420)]).toEqual([null, "0"]);
    } finally {
      delete (HTMLElement.prototype as { scrollWidth?: number }).scrollWidth;
      delete (HTMLElement.prototype as { clientWidth?: number }).clientWidth;
    }
  });

  it("puts a named but empty header's name in it, out of sight", () => {
    render(
      <table>
        <thead>
          <tr>
            <Th aria-label="Actions" />
          </tr>
        </thead>
      </table>,
    );
    const words = screen.getByRole("columnheader", { name: "Actions" }).firstElementChild!;
    expect([words.textContent, words.className]).toEqual(["Actions", "sr-only"]);
  });
});
