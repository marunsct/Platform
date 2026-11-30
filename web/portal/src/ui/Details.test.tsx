// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Details } from "./Details";
import { ToastProvider } from "./Toast";

describe("Details", () => {
  it("shows the facts, with the whole record as JSON in a pre behind Show JSON", () => {
    const { container } = render(
      <ToastProvider>
        <Details id="e1" facts={[{ label: "Actor", value: "Ann" }]} json={{ hash: "abc" }} />
      </ToastProvider>,
    );
    expect(screen.getByText("Actor")).not.toBeNull();
    const disclosure = container.querySelector("details")!;
    expect(disclosure.open).toBe(false);
    expect(container.querySelector("pre")!.textContent).toContain('"hash": "abc"');
    fireEvent.click(screen.getByText("Show JSON"));
    expect(disclosure.open).toBe(true);
  });
});
