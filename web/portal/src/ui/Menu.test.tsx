// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { Menu, MenuItem, MenuLabel, MenuSeparator } from "./Menu";

function view(onSelect = vi.fn()) {
  render(
    <>
      <Menu
        trigger={({ open, toggle }) => (
          <button aria-haspopup="menu" aria-expanded={open} onClick={toggle}>
            Ann
          </button>
        )}
      >
        {(close) => (
          <>
            <MenuLabel>Theme</MenuLabel>
            <MenuItem onSelect={() => {}}>Light</MenuItem>
            <MenuItem onSelect={() => {}}>Dark</MenuItem>
            <MenuItem onSelect={() => {}} disabled>
              Contrast
            </MenuItem>
            <MenuItem onSelect={() => {}}>System</MenuItem>
            <MenuSeparator />
            <MenuItem
              onSelect={() => {
                close();
                onSelect();
              }}
            >
              Sign out
            </MenuItem>
          </>
        )}
      </Menu>
      <button>Elsewhere</button>
    </>,
  );
  return screen.getByRole("button", { name: "Ann" });
}

const focused = () => document.activeElement!.textContent;
const press = (key: string) => fireEvent.keyDown(document.activeElement!, { key });

describe("Menu", () => {
  it("takes the focus when opened and moves it with arrows, Home, End and typing", () => {
    const trigger = view();
    trigger.focus();
    fireEvent.click(trigger);
    expect(screen.getByRole("menu")).not.toBeNull();
    expect(focused()).toBe("Light");
    press("ArrowDown");
    expect(focused()).toBe("Dark");
    press("ArrowDown");
    expect(focused()).toBe("System"); // the disabled entry is passed over
    press("End");
    expect(focused()).toBe("Sign out");
    press("ArrowDown");
    expect(focused()).toBe("Light");
    press("ArrowUp");
    expect(focused()).toBe("Sign out");
    press("Home");
    expect(focused()).toBe("Light");
    press("s");
    expect(focused()).toBe("System");
    press("i"); // "si"
    expect(focused()).toBe("Sign out");
  });

  it("opens from the arrow keys on the trigger, at the first or the last entry", () => {
    const trigger = view();
    trigger.focus();
    press("ArrowUp");
    expect(focused()).toBe("Sign out");
    press("Escape");
    press("ArrowDown");
    expect(focused()).toBe("Light");
  });

  it("gives the focus back on Escape and after choosing", () => {
    const onSelect = vi.fn();
    const trigger = view(onSelect);
    trigger.focus();
    fireEvent.click(trigger);
    press("Escape");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(trigger);
    fireEvent.click(trigger);
    fireEvent.click(screen.getByRole("menuitem", { name: "Sign out" }));
    expect(onSelect).toHaveBeenCalled();
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(trigger);
  });

  it("closes on Tab and on a click outside", () => {
    const trigger = view();
    trigger.focus();
    fireEvent.click(trigger);
    press("Tab");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(trigger);
    fireEvent.click(trigger);
    fireEvent.mouseDown(screen.getByRole("button", { name: "Elsewhere" }));
    expect(screen.queryByRole("menu")).toBeNull();
  });
});
