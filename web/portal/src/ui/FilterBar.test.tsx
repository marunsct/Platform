// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { useState } from "react";
import { FilterBar, SEARCH_DELAY_MS, type FilterField } from "./FilterBar";

const fields: FilterField[] = [
  { type: "search", name: "q", label: "Search tenants", placeholder: "Name or address name" },
  { type: "select", name: "status", label: "Status", options: [{ value: "", label: "all" }, { value: "suspended", label: "suspended" }] },
  { type: "date", name: "from", label: "From" },
];

describe("FilterBar", () => {
  function view() {
    const sent = vi.fn();
    function Bar() {
      const [values, setValues] = useState<Record<string, string>>({});
      return (
        <FilterBar
          fields={fields}
          values={values}
          onChange={(v) => {
            sent(v);
            setValues(v);
          }}
        />
      );
    }
    render(<Bar />);
    return sent;
  }

  it("names every filter and sends a choice at once", () => {
    const sent = view();
    expect(screen.getByRole("search", { name: "Filters" })).not.toBeNull();
    fireEvent.change(screen.getByLabelText("Status"), { target: { value: "suspended" } });
    fireEvent.change(screen.getByLabelText("From"), { target: { value: "2026-11-01" } });
    expect(sent).toHaveBeenLastCalledWith({ status: "suspended", from: "2026-11-01" });
  });

  it("sends a search when typing pauses, or at once on Enter", () => {
    vi.useFakeTimers();
    const sent = view();
    const search = screen.getByLabelText("Search tenants");
    fireEvent.change(search, { target: { value: "ac" } });
    act(() => void vi.advanceTimersByTime(SEARCH_DELAY_MS - 1));
    fireEvent.change(search, { target: { value: "acme " } });
    expect(sent).not.toHaveBeenCalled();
    act(() => void vi.advanceTimersByTime(SEARCH_DELAY_MS));
    expect(sent.mock.calls).toEqual([[{ q: "acme" }]]);
    expect(search).toHaveProperty("value", "acme "); // what is being typed is not rewritten
    fireEvent.change(search, { target: { value: "beta" } });
    fireEvent.keyDown(search, { key: "Enter" });
    expect(sent).toHaveBeenLastCalledWith({ q: "beta" });
  });

  it("offers Clear only while something is set", () => {
    vi.useFakeTimers();
    const sent = view();
    expect(screen.queryByRole("button", { name: "Clear" })).toBeNull();
    const search = screen.getByLabelText("Search tenants");
    fireEvent.change(search, { target: { value: "x" } });
    fireEvent.keyDown(search, { key: "Enter" });
    fireEvent.click(screen.getByRole("button", { name: "Clear" }));
    expect(sent).toHaveBeenLastCalledWith({});
    expect(search).toHaveProperty("value", "");
  });
});
