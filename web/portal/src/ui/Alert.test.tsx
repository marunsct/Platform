// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Banner, InlineAlert } from "./Alert";

describe("InlineAlert", () => {
  it("announces nothing unless asked to", () => {
    const { rerender } = render(<InlineAlert tone="warning">Anyone with the link can join.</InlineAlert>);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    rerender(
      <InlineAlert tone="danger" role="alert">
        Refused.
      </InlineAlert>,
    );
    expect(screen.getByRole("alert").textContent).toBe("Refused.");
  });
});

describe("Banner", () => {
  it("is a named region with its actions, never a live region", () => {
    render(
      <Banner label="Support access request" actions={<button>Approve</button>}>
        An operator asks.
      </Banner>,
    );
    expect(screen.getByRole("region", { name: "Support access request" }).textContent).toContain("An operator asks.");
    expect(screen.getByRole("button", { name: "Approve" })).not.toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("can be a note", () => {
    render(<Banner role="note">You are an installation operator.</Banner>);
    expect(screen.getByRole("note")).not.toBeNull();
  });
});
