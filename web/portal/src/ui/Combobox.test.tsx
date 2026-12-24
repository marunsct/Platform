// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { useState } from "react";
import { Combobox } from "./Combobox";
import { Dialog } from "./Dialog";
import { Field } from "./Input";

const options = [
  { value: "u1", label: "Ann", description: "ann@acme.test" },
  { value: "u2", label: "Ben", description: "ben@acme.test" },
  { value: "u3", label: "Cat", description: "cat@acme.test", disabled: true },
  { value: "u4", label: "Dan", description: "dan@acme.test" },
];

function Member({ onChange = () => {} }: { onChange?: (v: string) => void }) {
  const [value, setValue] = useState("");
  return (
    <Field label="Member">
      {(id) => (
        <Combobox
          id={id}
          options={options}
          value={value}
          onChange={(v) => {
            setValue(v);
            onChange(v);
          }}
        />
      )}
    </Field>
  );
}

const box = () => screen.getByRole("combobox", { name: "Member" }) as HTMLInputElement;
const key = (k: string) => fireEvent.keyDown(box(), { key: k });
const activeName = () => document.getElementById(box().getAttribute("aria-activedescendant")!)!.textContent;

describe("Combobox", () => {
  it("moves with wrapping arrows, Home and End, skips what cannot be chosen, and chooses with Enter", () => {
    const onChange = vi.fn();
    render(<Member onChange={onChange} />);
    expect(box().getAttribute("aria-expanded")).toBe("false");
    key("ArrowDown");
    expect(box().getAttribute("aria-expanded")).toBe("true");
    expect(activeName()).toContain("Ann");
    key("ArrowUp");
    expect(activeName()).toContain("Dan");
    key("ArrowDown");
    expect(activeName()).toContain("Ann");
    key("ArrowDown");
    key("ArrowDown");
    expect(activeName()).toContain("Dan"); // Cat is disabled
    key("Home");
    expect(activeName()).toContain("Ann");
    key("End");
    key("Enter");
    expect(onChange).toHaveBeenCalledWith("u4");
    expect(box().value).toBe("Dan");
    expect(screen.queryByRole("listbox")).toBeNull();
  });

  it("finds by either line, says when nothing matches, and has no live region when closed", () => {
    render(<Member />);
    expect(screen.queryByRole("status")).toBeNull();
    fireEvent.change(box(), { target: { value: "ben@" } });
    expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual(["Benben@acme.test"]);
    expect(screen.getByRole("status").textContent).toBe("Matches shown: 1");
    fireEvent.change(box(), { target: { value: "zed" } });
    expect(screen.queryByRole("option")).toBeNull();
    expect(screen.getByRole("status").textContent).toBe("No matches.");
    fireEvent.blur(box());
    expect(screen.queryByRole("status")).toBeNull();
    expect(box().value).toBe("");
  });

  it("closes its list on Escape without closing the dialog around it", () => {
    const onClose = vi.fn();
    render(
      <Dialog open onClose={onClose} title="Grant a role">
        <Member />
      </Dialog>,
    );
    key("ArrowDown");
    expect(key("Escape")).toBe(false); // prevented: the dialog's own Escape does not happen
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(key("Escape")).toBe(true);
  });

  it("shows at most 100 options and says that typing finds the others", () => {
    render(<Combobox aria-label="Many" options={Array.from({ length: 250 }, (_, i) => ({ value: `v${i}`, label: `Option ${i}` }))} value="" onChange={() => {}} />);
    const input = screen.getByRole("combobox", { name: "Many" });
    fireEvent.click(input);
    expect(screen.getAllByRole("option")).toHaveLength(100);
    expect(screen.getByRole("status").textContent).toBe("The first 100: type to find others.");
    fireEvent.change(input, { target: { value: "option 249" } });
    expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual(["Option 249"]);
  });

  it("leaves the matching to a search, narrowing what is at hand until it answers", () => {
    const onSearch = vi.fn();
    const props = { "aria-label": "Person", value: "", onChange: () => {}, onSearch, options: options.slice(0, 2) };
    const view = render(<Combobox {...props} />);
    const input = screen.getByRole("combobox", { name: "Person" });
    fireEvent.change(input, { target: { value: "zoe" } });
    expect(onSearch).toHaveBeenLastCalledWith("zoe");
    view.rerender(<Combobox {...props} loading />);
    expect(screen.queryByRole("option")).toBeNull();
    expect(screen.getByRole("status").textContent).toBe("Searching…");
    view.rerender(<Combobox {...props} options={[{ value: "u9", label: "Zoë" }]} />);
    expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual(["Zoë"]);
    fireEvent.keyDown(input, { key: "Escape" });
    expect(onSearch).toHaveBeenLastCalledWith("");
  });
});
