// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { EmptyState } from "./EmptyState";

describe("EmptyState", () => {
  it("says what is empty, offers one action and may link to the guide", () => {
    render(
      <EmptyState title="No workspaces" action={<button>New workspace</button>} link={{ href: "https://example.test/guide", label: "About workspaces" }}>
        Workspaces divide an organisation.
      </EmptyState>,
    );
    expect(screen.getByText("No workspaces")).not.toBeNull();
    expect(screen.getByRole("button", { name: "New workspace" })).not.toBeNull();
    const link = screen.getByRole("link", { name: "About workspaces" });
    expect([link.getAttribute("target"), link.getAttribute("rel")]).toEqual(["_blank", "noreferrer"]);
    expect(screen.queryByRole("status")).toBeNull();
  });

  it.each(["people", "key", "list", "plug"] as const)("draws %s as decoration in the text colour", (kind) => {
    const { container } = render(<EmptyState illustration={kind} title="Nothing" />);
    const svg = container.querySelector(`svg[data-illustration="${kind}"]`)!;
    expect([svg.getAttribute("aria-hidden"), svg.getAttribute("stroke")]).toEqual(["true", "currentColor"]);
  });

  it("uses the display size when it is the whole page", () => {
    render(<EmptyState size="page" title="Page not found" />);
    expect(screen.getByText("Page not found").className).toContain("text-display");
  });
});
