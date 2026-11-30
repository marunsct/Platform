// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Popover } from "./Popover";

describe("Popover", () => {
  it("is a named dialog that takes the focus and gives it back on Escape", () => {
    render(
      <Popover label="How people join" trigger={({ props }) => <button {...props}>About joining</button>}>
        <a href="/x">Single sign-on</a>
      </Popover>,
    );
    const trigger = screen.getByRole("button", { name: "About joining" });
    trigger.focus();
    fireEvent.click(trigger);
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    expect(screen.getByRole("dialog", { name: "How people join" }).id).toBe(trigger.getAttribute("aria-controls"));
    expect(document.activeElement).toBe(screen.getByRole("link", { name: "Single sign-on" }));
    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(trigger);
  });

  it("closes on a click outside", () => {
    render(
      <Popover label="Help" trigger={({ props }) => <button {...props}>Help</button>}>
        Words
      </Popover>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Help" }));
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("dialog")).toBeNull();
  });
});
