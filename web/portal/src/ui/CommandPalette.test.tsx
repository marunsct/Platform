// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { CommandPalette, type Command } from "./CommandPalette";

function view() {
  const ran: string[] = [];
  const onClose = vi.fn();
  const onQueryChange = vi.fn();
  const command = (id: string, label: string, group: string, extra: Partial<Command> = {}): Command => ({ id, label, group, run: () => ran.push(id), ...extra });
  const commands = [command("members", "Members", "Pages"), command("roles", "Roles", "Pages", { keywords: "permissions" }), command("invite", "Invite people", "Actions"), command("found", "Ann Smith", "People", { matched: true })];
  const palette = (open: boolean) => <CommandPalette open={open} onClose={onClose} commands={commands} onQueryChange={onQueryChange} />;
  const { rerender } = render(palette(true));
  return { ran, onClose, onQueryChange, rerender: (open: boolean) => rerender(palette(open)) };
}
const box = () => screen.getByRole("combobox", { name: "Search pages and actions" });
const key = (k: string) => fireEvent.keyDown(box(), { key: k });
const active = () => document.getElementById(box().getAttribute("aria-activedescendant")!)!.textContent;
const options = () => screen.queryAllByRole("option").map((o) => o.textContent);

describe("CommandPalette", () => {
  it("is a dialog with a focused combobox and a grouped listbox", () => {
    view();
    expect(screen.getByRole("dialog", { name: "Search" })).not.toBeNull();
    expect(document.activeElement).toBe(box());
    expect(box().getAttribute("aria-controls")).toBe(screen.getByRole("listbox", { name: "Results" }).id);
    expect(screen.getAllByRole("group").map((g) => g.getAttribute("aria-label"))).toEqual(["Pages", "Actions", "People"]);
  });

  it("moves with wrapping arrows, Home and End, and runs with Enter after closing", () => {
    const p = view();
    expect(active()).toBe("Members");
    key("ArrowUp");
    expect(active()).toBe("Ann Smith");
    key("ArrowDown");
    key("ArrowDown");
    expect(active()).toBe("Roles");
    key("End");
    key("Home");
    key("ArrowDown");
    key("Enter");
    expect(p.ran).toEqual(["roles"]);
    expect(p.onClose).toHaveBeenCalled();
  });

  it("filters by label, group and keywords, keeps what the server matched and counts the results", () => {
    const p = view();
    fireEvent.change(box(), { target: { value: "permis" } });
    expect(p.onQueryChange).toHaveBeenLastCalledWith("permis");
    expect(options()).toEqual(["Roles", "Ann Smith"]);
    expect(screen.getByRole("status").textContent).toBe("Results shown: 2");
    fireEvent.change(box(), { target: { value: "actions invite" } });
    expect(options()).toEqual(["Invite people", "Ann Smith"]);
  });

  it("has nothing, and no live region, while closed, and starts empty again", () => {
    const p = view();
    fireEvent.change(box(), { target: { value: "ro" } });
    p.rerender(false);
    expect(screen.queryByRole("status")).toBeNull();
    p.rerender(true);
    expect(box()).toHaveProperty("value", "");
  });
});
