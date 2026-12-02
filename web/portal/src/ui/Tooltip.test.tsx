// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { Tooltip } from "./Tooltip";

describe("Tooltip", () => {
  const view = () =>
    render(
      <Tooltip label="May read reports">
        <button>report.read</button>
      </Tooltip>,
    );

  it("opens on focus, describes its control and closes on Escape", () => {
    view();
    const button = screen.getByRole("button", { name: "report.read" });
    fireEvent.focus(button);
    const tip = screen.getByRole("tooltip");
    expect(tip.textContent).toBe("May read reports");
    expect(button.getAttribute("aria-describedby")).toBe(tip.id);
    expect(fireEvent.keyDown(button, { key: "Escape" })).toBe(false); // handled here: a dialog around stays open
    expect(screen.queryByRole("tooltip")).toBeNull();
  });

  it("opens on hover after a moment and stays while the pointer is on it", () => {
    vi.useFakeTimers();
    view();
    const wrapper = screen.getByRole("button").parentElement!;
    fireEvent.mouseEnter(wrapper);
    expect(screen.queryByRole("tooltip")).toBeNull();
    act(() => void vi.advanceTimersByTime(300));
    fireEvent.mouseLeave(wrapper);
    fireEvent.mouseEnter(wrapper);
    act(() => void vi.advanceTimersByTime(300));
    expect(screen.queryByRole("tooltip")).not.toBeNull();
    fireEvent.mouseLeave(wrapper);
    act(() => void vi.advanceTimersByTime(100));
    expect(screen.queryByRole("tooltip")).toBeNull();
  });
});
