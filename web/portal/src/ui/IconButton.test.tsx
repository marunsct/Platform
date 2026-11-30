// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { IconButton } from "./IconButton";

describe("IconButton", () => {
  it("takes its name from the label, which the tooltip shows on focus without saying it twice", () => {
    render(
      <IconButton label="Copy address">
        <svg />
      </IconButton>,
    );
    const button = screen.getByRole("button", { name: "Copy address" });
    fireEvent.focus(button);
    expect(screen.getByText("Copy address").getAttribute("aria-hidden")).toBe("true");
    expect(button.getAttribute("aria-describedby")).toBeNull();
    fireEvent.blur(button);
    expect(screen.queryByText("Copy address")).toBeNull();
  });
});
