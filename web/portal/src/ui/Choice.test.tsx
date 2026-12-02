// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { Checkbox, RadioCards, Switch } from "./Choice";

describe("Checkbox", () => {
  it("is named by its label and described by its description", () => {
    render(<Checkbox label="Dedicated" description="For one organisation" />);
    const box = screen.getByRole("checkbox", { name: "Dedicated" });
    expect(document.getElementById(box.getAttribute("aria-describedby")!)!.textContent).toBe("For one organisation");
    fireEvent.click(screen.getByText("Dedicated"));
    expect(box).toHaveProperty("checked", true);
  });
});

describe("Switch", () => {
  it("is a named switch, a button that turns the other way", () => {
    const onChange = vi.fn();
    render(<Switch label="Let people join by signing up" checked={false} onChange={onChange} />);
    const control = screen.getByRole("switch", { name: "Let people join by signing up" });
    expect(control.tagName).toBe("BUTTON"); // Space and Enter come from the element
    expect(control.getAttribute("aria-checked")).toBe("false");
    fireEvent.click(control);
    expect(onChange).toHaveBeenCalledWith(true);
  });
});

describe("RadioCards", () => {
  it("is a named group of native radios, one of them chosen", () => {
    const onChange = vi.fn();
    render(
      <RadioCards
        label="Who may open this organisation"
        value="off"
        onChange={onChange}
        options={[
          { value: "off", label: "Nobody" },
          { value: "approval", label: "With approval", description: "An owner approves each request" },
        ]}
      />,
    );
    expect(screen.getByRole("group", { name: "Who may open this organisation" })).not.toBeNull();
    expect(screen.getByRole("radio", { name: "Nobody" })).toHaveProperty("checked", true);
    const other = screen.getByRole("radio", { name: "With approval" });
    expect(other.getAttribute("name")).toBe(screen.getByRole("radio", { name: "Nobody" }).getAttribute("name"));
    fireEvent.click(other);
    expect(onChange).toHaveBeenCalledWith("approval");
  });
});
