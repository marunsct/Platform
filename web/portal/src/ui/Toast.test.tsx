// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { Dialog } from "./Dialog";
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

  it("does not wait for a pointer that was on one dismissed before it", () => {
    const { press } = view();
    press("fail");
    press("save");
    fireEvent.mouseEnter(screen.getByRole("alert").parentElement!);
    // the browser says nothing of a pointer whose element was taken away
    fireEvent.click(screen.getAllByRole("button", { name: "Dismiss" })[0]!);
    pass(TOAST_MS);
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

describe("Toast while a dialog is open", () => {
  // what is outside an open modal dialog is inert: not to be pressed, and not in the accessibility tree
  const view = (sheet: boolean, confirm: boolean) => (
    <ToastProvider>
      <Buttons />
      <Dialog open={sheet} onClose={() => {}} title="Manage Bob" />
      <Dialog open={confirm} onClose={() => {}} title="Sign out?" />
    </ToastProvider>
  );
  const holder = (text: string) => screen.getByText(text).closest("dialog")?.querySelector("h2")?.textContent;

  it("is in the dialog that was opened last, and moves out when that closes", () => {
    const { rerender } = render(view(false, false));
    fireEvent.click(screen.getByText("fail"));
    expect(holder("Couldn't save")).toBeUndefined();
    rerender(view(true, false));
    expect(holder("Couldn't save")).toBe("Manage Bob");
    rerender(view(true, true));
    expect(holder("Couldn't save")).toBe("Sign out?");
    rerender(view(true, false));
    expect(holder("Couldn't save")).toBe("Manage Bob");
    rerender(view(false, false));
    expect(holder("Couldn't save")).toBeUndefined();
    expect(screen.getAllByRole("alert")).toHaveLength(1);
  });

  it("comes into a live region that was there before it", () => {
    render(view(true, false));
    const live = screen.getByRole("dialog").querySelector("[aria-live]")!;
    expect(live.childElementCount).toBe(0);
    fireEvent.click(screen.getByText("save"));
    expect(live.contains(screen.getByRole("status"))).toBe(true);
  });

  it("is not lost with a dialog that is taken off the page while open", () => {
    const { rerender } = render(view(true, false));
    fireEvent.click(screen.getByText("save"));
    rerender(
      <ToastProvider>
        <Buttons />
      </ToastProvider>,
    );
    expect(screen.getByRole("status").textContent).toBe("Saved");
  });

  it("stays no longer for having moved", () => {
    vi.useFakeTimers();
    const { rerender } = render(view(false, false));
    fireEvent.click(screen.getByText("save"));
    pass(3000);
    rerender(view(true, false));
    pass(1000);
    expect(screen.queryByRole("status")).toBeNull();
  });
});
