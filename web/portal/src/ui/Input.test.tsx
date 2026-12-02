// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Field, Input, Select, Textarea } from "./Input";

describe("Field", () => {
  it("names its control and describes it by the hint", () => {
    render(
      <Field label="Name" hint="Shown to members">
        {(id) => <Input id={id} />}
      </Field>,
    );
    const input = screen.getByLabelText("Name");
    expect(document.getElementById(input.getAttribute("aria-describedby")!)!.textContent).toBe("Shown to members");
    expect(input.getAttribute("aria-invalid")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it.each([
    ["input", (id: string) => <Input id={id} />],
    ["select", (id: string) => <Select id={id}><option>a</option></Select>],
    ["textarea", (id: string) => <Textarea id={id} />],
  ])("marks a %s invalid and announces the error in place of the hint", (_, control) => {
    render(
      <Field label="Name" hint="Shown to members" error="Give a name.">
        {control}
      </Field>,
    );
    const field = screen.getByLabelText("Name");
    expect(field.getAttribute("aria-invalid")).toBe("true");
    expect(screen.getByRole("alert").id).toBe(field.getAttribute("aria-describedby"));
    expect(screen.queryByText("Shown to members")).toBeNull();
  });

  it("leaves a second control in the field alone", () => {
    render(
      <Field label="Address" error="Wrong.">
        {(id) => (
          <>
            <Input id={id} />
            <Input aria-label="Port" />
          </>
        )}
      </Field>,
    );
    expect(screen.getByLabelText("Port").getAttribute("aria-invalid")).toBeNull();
  });
});
