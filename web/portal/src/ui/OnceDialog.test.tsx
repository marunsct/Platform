// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { OnceDialog } from "./OnceDialog";
import { ToastProvider } from "./Toast";

const secret = { title: "Agent credentials", label: "Client secret", value: "mts_1", hint: "Token endpoint: https://id.test/token", also: [{ label: "Client ID", value: "agent-1" }] };

describe("OnceDialog", () => {
  it("shows the values once, ignores a click outside and forgets them when closed", () => {
    const onClose = vi.fn();
    const view = (s: typeof secret | null) => (
      <ToastProvider>
        <OnceDialog secret={s} onClose={onClose} />
      </ToastProvider>
    );
    const { rerender, container } = render(view(secret));
    const dialog = screen.getByRole("dialog", { name: "Agent credentials" });
    expect(screen.getByLabelText("Client ID")).toHaveProperty("value", "agent-1");
    expect(screen.getByLabelText("Client secret")).toHaveProperty("value", "mts_1");
    expect(screen.getByText("Token endpoint: https://id.test/token")).not.toBeNull();
    fireEvent.pointerDown(dialog);
    fireEvent.click(dialog);
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "I have copied it" }));
    expect(onClose).toHaveBeenCalled();
    rerender(view(null));
    expect(container.innerHTML).not.toContain("mts_1");
  });

  it("titled like its field, is told apart from it by name", () => {
    render(
      <ToastProvider>
        <OnceDialog secret={{ title: "Client secret", label: "Client secret", value: "x" }} onClose={() => {}} />
      </ToastProvider>,
    );
    expect(screen.getByRole("dialog", { name: "Client secret dialog" })).not.toBeNull();
    expect(screen.getByLabelText("Client secret").tagName).toBe("INPUT");
  });
});
