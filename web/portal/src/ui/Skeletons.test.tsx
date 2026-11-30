// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { CardSkeleton, FormSkeleton, HeaderSkeleton, TableSkeleton } from "./Skeletons";

describe("skeletons", () => {
  it.each([
    ["table", <TableSkeleton columns={3} rows={2} />],
    ["cards", <CardSkeleton count={2} />],
    ["form", <FormSkeleton />],
    ["header", <HeaderSkeleton />],
  ])("a %s skeleton is busy, named Loading and pulses: what the browser tests wait for", (_, skeleton) => {
    render(skeleton);
    const group = screen.getByRole("group", { name: "Loading" });
    expect(group.getAttribute("aria-busy")).toBe("true");
    expect(group.querySelector(".animate-pulse")).not.toBeNull();
  });

  it("a table skeleton has the table's shape", () => {
    const { container } = render(<TableSkeleton columns={["Name", "Status"]} rows={3} />);
    expect(container.querySelectorAll("tbody tr")).toHaveLength(3);
    expect(container.querySelectorAll("tbody tr:first-child td")).toHaveLength(2);
  });
});
