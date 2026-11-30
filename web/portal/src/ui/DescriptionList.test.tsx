// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { DescriptionList } from "./DescriptionList";
import { ToastProvider } from "./Toast";

const view = () =>
  render(
    <ToastProvider>
      <DescriptionList items={[{ label: "Address name", value: "acme", copy: "acme", mono: true }, { label: "Plan", value: "Team" }]} />
    </ToastProvider>,
  );

describe("DescriptionList", () => {
  it("lists names and values, with a named copy button where a value is copied", async () => {
    const writeText = vi.fn(async () => {});
    Object.assign(navigator, { clipboard: { writeText } });
    const { container } = view();
    expect([...container.querySelectorAll("dt")].map((e) => e.textContent)).toEqual(["Address name", "Plan"]);
    expect(screen.getAllByRole("button")).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: "Copy Address name" }));
    expect(writeText).toHaveBeenCalledWith("acme");
    await waitFor(() => expect(screen.getByRole("status").textContent).toBe("Copied"));
    Object.assign(navigator, { clipboard: undefined });
  });

  it("selects the value when there is no clipboard", async () => {
    view();
    fireEvent.click(screen.getByRole("button", { name: "Copy Address name" }));
    await waitFor(() => expect(window.getSelection()!.toString()).toBe("acme"));
  });
});
