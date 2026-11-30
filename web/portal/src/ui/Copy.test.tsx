// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { COPY_FAILED, CopyField, SecretField } from "./Copy";
import { ToastProvider } from "./Toast";

afterEach(() => {
  Object.assign(navigator, { clipboard: undefined });
});

describe("CopyField", () => {
  const view = () =>
    render(
      <ToastProvider>
        <CopyField label="TXT record" value="matura-verify=abc" />
      </ToastProvider>,
    );

  it("is a read-only labelled value with a Copy button", async () => {
    const writeText = vi.fn(async () => {});
    Object.assign(navigator, { clipboard: { writeText } });
    view();
    const field = screen.getByLabelText("TXT record") as HTMLInputElement;
    expect([field.value, field.readOnly]).toEqual(["matura-verify=abc", true]);
    fireEvent.click(screen.getByRole("button", { name: "Copy" }));
    await waitFor(() => expect(screen.getByRole("status").textContent).toBe("Copied"));
    expect(writeText).toHaveBeenCalledWith("matura-verify=abc");
  });

  it.each([
    ["is missing, as over plain HTTP", undefined],
    ["refuses", { writeText: () => Promise.reject(new Error("denied")) }],
  ])("selects the text and says so when the clipboard %s", async (_, clipboard) => {
    Object.assign(navigator, { clipboard });
    view();
    const field = screen.getByLabelText("TXT record") as HTMLInputElement;
    fireEvent.click(screen.getByRole("button", { name: "Copy" }));
    await screen.findByText(COPY_FAILED);
    expect(document.activeElement).toBe(field);
    expect([field.selectionStart, field.selectionEnd]).toEqual([0, field.value.length]);
    expect(document.getElementById(field.getAttribute("aria-describedby")!)!.textContent).toBe(COPY_FAILED);
  });
});

describe("SecretField", () => {
  it("hides its value until asked, and shows it when it has to be copied by hand", async () => {
    render(
      <ToastProvider>
        <SecretField label="Client secret" value="s3cret" />
      </ToastProvider>,
    );
    const field = screen.getByLabelText("Client secret", { selector: "input" }) as HTMLInputElement;
    expect(field.type).toBe("password");
    const reveal = screen.getByRole("button", { name: "Reveal Client secret" });
    fireEvent.click(reveal);
    expect([field.type, reveal.getAttribute("aria-pressed")]).toEqual(["text", "true"]);
    fireEvent.click(reveal);
    fireEvent.click(screen.getByRole("button", { name: "Copy" }));
    await screen.findByText(COPY_FAILED);
    expect(field.type).toBe("text");
  });
});
