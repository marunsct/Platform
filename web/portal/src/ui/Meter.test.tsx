// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Meter } from "./Meter";

describe("Meter", () => {
  it("says used of limit, as words and as a named meter", () => {
    const { container } = render(<Meter label="Members" used={1} limit={5} />);
    const meter = screen.getByRole("meter", { name: "Members" });
    expect([meter.getAttribute("aria-valuenow"), meter.getAttribute("aria-valuemax"), meter.getAttribute("aria-valuetext")]).toEqual(["1", "5", "1 of 5"]);
    expect(container.querySelector("rect")!.getAttribute("width")).toBe("20%");
    expect(container.querySelector("[style]")).toBeNull(); // the policy refuses style attributes in markup
  });

  it("says when the limit is reached", () => {
    render(<Meter label="Members" used={6} limit={5} />);
    expect(screen.getByText("6 of 5, at the limit")).not.toBeNull();
    expect(screen.getByRole("meter").getAttribute("aria-valuenow")).toBe("5");
  });

  it("has no bar without a limit", () => {
    render(<Meter label="Apps" used={2} limit={null} />);
    expect(screen.getByText("2, no limit")).not.toBeNull();
    expect(screen.queryByRole("meter")).toBeNull();
  });
});
