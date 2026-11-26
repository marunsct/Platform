// @vitest-environment jsdom
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { ConfirmDialog, Dialog } from "./Dialog";
import { Input } from "./Input";

// jsdom has the <dialog> element but none of its behaviour
HTMLDialogElement.prototype.showModal = function () {
  this.open = true;
};
HTMLDialogElement.prototype.close = function () {
  this.open = false;
};
afterEach(cleanup);

describe("Dialog", () => {
  // A browser ignores focus() on anything inside a closed <dialog>, and showModal() then focuses the first button
  // (Close): a field that asks for the focus must get it after the dialog is open.
  it("gives the focus to an autoFocus field once it is open", () => {
    const openAtFocus: boolean[] = [];
    const view = (open: boolean) => (
      <Dialog open={open} onClose={() => {}} title="Invite someone">
        <Input aria-label="Email" autoFocus onFocus={(e) => openAtFocus.push(e.currentTarget.closest("dialog")!.open)} />
      </Dialog>
    );
    const { rerender } = render(view(false));
    rerender(view(true));
    expect(openAtFocus).toEqual([true]);
    expect(document.activeElement).toBe(screen.getByLabelText("Email"));
  });

  it("does not give the focus to a destructive action, which Enter would then run", () => {
    render(<ConfirmDialog open onClose={() => {}} onConfirm={() => {}} title="Rotate?" description="" confirmLabel="Rotate secret" danger />);
    expect(document.activeElement).not.toBe(screen.getByRole("button", { name: "Rotate secret" }));
  });
});
