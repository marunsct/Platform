// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useState } from "react";
import { Combobox } from "./Combobox";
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

  it("closes on a click on the backdrop, not on a selection dragged out of the dialog", () => {
    const onClose = vi.fn();
    const { container } = render(
      <Dialog open onClose={onClose} title="Invite someone">
        <Input aria-label="Email" />
      </Dialog>,
    );
    const dialog = container.querySelector("dialog")!;
    // the browser sends the click of such a drag to the dialog, the nearest common ancestor of its two ends
    fireEvent.pointerDown(screen.getByLabelText("Email"));
    fireEvent.click(dialog);
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.pointerDown(dialog);
    fireEvent.click(dialog);
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});

describe("Dialog, the redesign's additions", () => {
  it("is named by its title and described by its description", () => {
    render(
      <Dialog open onClose={() => {}} title="Invite someone" description="They get an email.">
        <Input aria-label="Email" />
      </Dialog>,
    );
    const dialog = screen.getByRole("dialog", { name: "Invite someone" });
    expect(document.getElementById(dialog.getAttribute("aria-describedby")!)!.textContent).toBe("They get an email.");
  });

  it("scrolls its body and keeps the header and footer out of the scrolling part", () => {
    render(
      <Dialog open onClose={() => {}} title="Long form" footer={<button>Save</button>}>
        <Input aria-label="Email" />
      </Dialog>,
    );
    const body = screen.getByLabelText("Email").parentElement!;
    expect(body.className).toContain("overflow-y-auto");
    expect(body.contains(screen.getByRole("heading", { name: "Long form" }))).toBe(false);
    expect(body.contains(screen.getByRole("button", { name: "Save" }))).toBe(false);
  });

  it("can be a sheet, and has the three widths", () => {
    const { container, rerender } = render(<Dialog open onClose={() => {}} title="Manage Ann" variant="sheet" />);
    expect(container.querySelector("dialog")!.className).toContain("dialog-sheet");
    rerender(<Dialog open onClose={() => {}} title="New tenant" size="lg" />);
    expect(container.querySelector("dialog")!.className).toContain("dialog-lg");
  });

  it("removes content that must not be shown again as soon as it closes, even where closing animates", () => {
    HTMLElement.prototype.getAnimations = () => [{ finished: new Promise(() => {}) } as unknown as Animation];
    try {
      const view = (open: boolean) => (
        <Dialog open={open} onClose={() => {}} title="Secret" backdropClose={false}>
          <p>mts_1</p>
        </Dialog>
      );
      const { rerender, container } = render(view(true));
      rerender(view(false));
      expect(container.textContent).not.toContain("mts_1");
    } finally {
      delete (HTMLElement.prototype as Partial<HTMLElement>).getAnimations;
    }
  });

  it("keeps what it showed while it leaves, out of reach, and removes it when the exit has ended", async () => {
    let done!: () => void;
    const finished = new Promise<void>((resolve) => (done = resolve));
    HTMLElement.prototype.getAnimations = () => [{ finished } as unknown as Animation];
    try {
      const view = (open: boolean, name: string) => (
        <Dialog open={open} onClose={() => {}} title="Remove">
          <p>{name}</p>
        </Dialog>
      );
      const { rerender, container } = render(view(true, "Ann"));
      rerender(view(false, ""));
      const dialog = container.querySelector("dialog")!;
      expect([dialog.open, dialog.getAttribute("aria-hidden"), dialog.textContent!.includes("Ann")]).toEqual([false, "true", true]);
      await act(async () => done());
      expect(dialog.textContent).toBe("");
    } finally {
      delete (HTMLElement.prototype as Partial<HTMLElement>).getAnimations;
    }
  });
});

describe("Dialog with a form", () => {
  const view = (open: boolean, onClose: () => void) => (
    <Dialog open={open} onClose={onClose} title="Register instance" onSubmit={() => {}}>
      <Input aria-label="Name" />
      <Combobox aria-label="App" options={[{ value: "canvas", label: "Canvas" }]} value="" onChange={() => {}} />
    </Dialog>
  );
  const outside = () => {
    fireEvent.pointerDown(screen.getByRole("dialog"));
    fireEvent.click(screen.getByRole("dialog"));
  };

  it("is not closed by a click outside once something was typed, until it is opened again", () => {
    const onClose = vi.fn();
    const { rerender } = render(view(true, onClose));
    fireEvent.input(screen.getByLabelText("Name"), { target: { value: "orders-db" } });
    outside();
    expect(onClose).not.toHaveBeenCalled();
    fireEvent(screen.getByRole("dialog"), new Event("cancel", { cancelable: true }));
    expect(onClose).toHaveBeenCalledTimes(1);
    rerender(view(false, onClose));
    rerender(view(true, onClose));
    outside();
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("counts a choice from a list as typed", () => {
    const onClose = vi.fn();
    render(view(true, onClose));
    fireEvent.click(screen.getByLabelText("App"));
    fireEvent.click(screen.getByRole("option", { name: "Canvas" }));
    outside();
    expect(onClose).not.toHaveBeenCalled();
  });
});

describe("Dialog shown once", () => {
  it("is left by its footer only: no Close button, and neither Escape nor a click outside", () => {
    const onClose = vi.fn();
    render(
      <Dialog open once onClose={onClose} title="Secret" footer={<button onClick={onClose}>Done</button>}>
        <p>mts_1</p>
      </Dialog>,
    );
    const dialog = screen.getByRole("dialog") as HTMLDialogElement;
    expect(screen.queryByRole("button", { name: "Close" })).toBeNull();
    expect(dialog.getAttribute("closedby")).toBe("none");
    const escape = new Event("cancel", { cancelable: true });
    fireEvent(dialog, escape);
    expect(escape.defaultPrevented).toBe(true);
    fireEvent.pointerDown(dialog);
    fireEvent.click(dialog);
    // a browser may close it all the same when Escape is pressed again: it opens again
    dialog.open = false;
    fireEvent(dialog, new Event("close"));
    expect([dialog.open, onClose.mock.calls.length, dialog.textContent!.includes("mts_1")]).toEqual([true, 0, true]);
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});

describe("ConfirmDialog", () => {
  it("says why the server refused", () => {
    const view = (error?: string) => <ConfirmDialog open onClose={() => {}} onConfirm={() => {}} title="Delete Robot?" description="For good." confirmLabel="Delete" danger error={error} />;
    const { rerender } = render(view());
    expect(screen.queryByRole("alert")).toBeNull();
    rerender(view("It runs a sync."));
    expect(screen.getByRole("alert").textContent).toBe("It runs a sync.");
  });

  it("lists the consequences, wants the name typed, and confirms by its last button", () => {
    const onConfirm = vi.fn();
    const { container } = render(<ConfirmDialog open onClose={() => {}} onConfirm={onConfirm} title="Delete Acme?" description="For good." confirmLabel="Delete" variant="danger" confirmText="acme" consequences={["Members lose access."]} />);
    expect(screen.getByText("Members lose access.")).toBeTruthy();
    const confirm = screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement;
    expect([...container.querySelectorAll("button")].at(-1)).toBe(confirm);
    expect(confirm.disabled).toBe(true);
    const field = screen.getByLabelText("Type acme to confirm");
    expect(document.activeElement).toBe(field);
    fireEvent.submit(field.closest("form")!);
    expect(onConfirm).not.toHaveBeenCalled();
    fireEvent.change(field, { target: { value: "acme" } });
    fireEvent.submit(field.closest("form")!);
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });
});

it("gives the focus back when it is taken off the page while open", () => {
  function Page() {
    const [open, setOpen] = useState(false);
    return (
      <>
        <button onClick={() => setOpen(true)}>Open it</button>
        {open ? (
          <Dialog open onClose={() => setOpen(false)} title="Short-lived">
            text
          </Dialog>
        ) : null}
      </>
    );
  }
  const closed = vi.spyOn(HTMLDialogElement.prototype, "close");
  render(<Page />);
  fireEvent.click(screen.getByRole("button", { name: "Open it" }));
  closed.mockClear();
  fireEvent.click(screen.getByRole("button", { name: "Close" }));
  expect(closed).toHaveBeenCalled(); // the browser returns the focus then
  closed.mockRestore();
});
