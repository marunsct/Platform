// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { FormDialog } from "./FormDialog";
import { Field, Input } from "./Input";

const form = (props: { error?: string; onSubmit?: () => void; disabled?: boolean }) => (
  <FormDialog open onClose={() => {}} title="New tenant" submitLabel="Create" onSubmit={props.onSubmit ?? (() => {})} error={props.error} disabled={props.disabled} fields={{ slug: /address name/ }}>
    {(errors) => (
      <Field label="Address name" error={errors.slug}>
        {(id) => <Input id={id} />}
      </Field>
    )}
  </FormDialog>
);

describe("FormDialog", () => {
  it("submits on Enter and by its button, which is the last in the dialog", () => {
    const onSubmit = vi.fn();
    render(form({ onSubmit }));
    const dialog = screen.getByRole("dialog", { name: "New tenant" });
    fireEvent.submit(screen.getByLabelText("Address name").closest("form")!);
    fireEvent.click(screen.getByRole("button", { name: "Create" }));
    expect(onSubmit).toHaveBeenCalledTimes(2);
    expect([...dialog.querySelectorAll("button")].at(-1)!.textContent).toBe("Create");
  });

  it("does not submit while the form is not ready", () => {
    const onSubmit = vi.fn();
    render(form({ onSubmit, disabled: true }));
    fireEvent.submit(screen.getByLabelText("Address name").closest("form")!);
    expect(onSubmit).not.toHaveBeenCalled();
  });

  it("shows a refusal about a field under it, and any other once above the buttons", () => {
    const { rerender } = render(form({ error: "That address name is taken." }));
    const field = screen.getByLabelText("Address name");
    expect(field.getAttribute("aria-invalid")).toBe("true");
    expect(screen.getByRole("alert").id).toBe(field.getAttribute("aria-describedby"));
    rerender(form({ error: "The plan does not allow more tenants." }));
    expect(screen.getByRole("alert").textContent).toBe("The plan does not allow more tenants.");
    expect(screen.getByLabelText("Address name").getAttribute("aria-invalid")).toBeNull();
  });
});
