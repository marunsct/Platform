// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { Drawer } from "./Drawer";

describe("Drawer", () => {
  it("is a named modal that Escape and a click beside it close, not one inside it", () => {
    const onClose = vi.fn();
    render(
      <Drawer open onClose={onClose} label="Menu">
        <a href="/x">Members</a>
      </Drawer>,
    );
    const drawer = screen.getByRole("dialog", { name: "Menu" });
    expect(drawer.tagName).toBe("DIALOG");
    expect(drawer.className).toContain("dialog-drawer");
    fireEvent.pointerDown(screen.getByRole("link"));
    fireEvent.click(drawer);
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.pointerDown(drawer);
    fireEvent.click(drawer);
    fireEvent(drawer, new Event("cancel", { cancelable: true }));
    expect(onClose).toHaveBeenCalledTimes(2);
  });
});
