// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ToastProvider, TOAST_MS, useToast } from "./Toast";

const undo = vi.fn();
function Buttons() {
  const toast = useToast();
  return (
    <>
      <button onClick={() => toast.success("Saved")}>save</button>
      <button onClick={() => toast.error("Couldn't save", "Try again.")}>fail</button>
      <button onClick={() => toast.info("Removed", undefined, { action: { label: "Undo", onClick: undo } })}>remove</button>
    </>
  );
}
function view() {
  vi.useFakeTimers();
  const { container } = render(
    <ToastProvider>
      <Buttons />
    </ToastProvider>,
  );
  return { live: () => container.querySelectorAll("[aria-live]"), press: (name: string) => fireEvent.click(screen.getByText(name)) };
}
const pass = (ms: number) => act(() => void vi.advanceTimersByTime(ms));

describe("Toast", () => {
  it("has one live region, with an alert for an error and a status otherwise", () => {
    const { live, press } = view();
    press("save");
    press("fail");
    expect(live()).toHaveLength(1);
    expect(screen.getByRole("status").textContent).toBe("Saved");
    expect(screen.getByRole("alert").textContent).toBe("Couldn't saveTry again.");
  });

  it("goes by itself, but an error stays until dismissed", () => {
    const { press } = view();
    press("save");
    press("fail");
    pass(TOAST_MS);
    expect(screen.queryByRole("status")).toBeNull();
    pass(60_000);
    expect(screen.getByRole("alert")).not.toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it.each([
    ["hovered", fireEvent.mouseEnter, fireEvent.mouseLeave],
    ["focused", fireEvent.focus, fireEvent.blur],
  ])("waits while it is %s", (_, start, end) => {
    const { press } = view();
    press("save");
    pass(3000);
    start(screen.getByRole("button", { name: "Dismiss" }));
    if (start === fireEvent.mouseEnter) start(screen.getByRole("status").parentElement!);
    pass(60_000);
    expect(screen.getByRole("status")).not.toBeNull();
    end(screen.getByRole("button", { name: "Dismiss" }));
    if (end === fireEvent.mouseLeave) end(screen.getByRole("status").parentElement!);
    pass(1000);
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("offers one action, which dismisses it", () => {
    const { press } = view();
    press("remove");
    fireEvent.click(screen.getByRole("button", { name: "Undo" }));
    expect(undo).toHaveBeenCalled();
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("keeps the errors when there are too many to show", () => {
    const { press } = view();
    press("fail");
    for (let i = 0; i < 6; i++) press("save");
    expect(screen.getAllByRole("status")).toHaveLength(3);
    expect(screen.getAllByRole("alert")).toHaveLength(1);
  });
});
