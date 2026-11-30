// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { PageHeader } from "./PageHeader";
import { DocumentTitleContext } from "./title";

describe("PageHeader", () => {
  it("has the page's one heading, with exactly the title", () => {
    render(<PageHeader title="Members" description="24 people" actions={<button>Invite people</button>} />);
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Members");
    expect(screen.getByText("24 people")).not.toBeNull();
  });

  it("sets the document's title where the shell says what follows, and puts it back", () => {
    document.title = "Matura";
    const { unmount, rerender } = render(<PageHeader title="Members" />);
    expect(document.title).toBe("Matura");
    rerender(
      <DocumentTitleContext.Provider value={["Acme", "Matura"]}>
        <PageHeader title="Members" />
      </DocumentTitleContext.Provider>,
    );
    expect(document.title).toBe("Members · Acme · Matura");
    unmount();
    expect(document.title).toBe("Matura");
  });

  it("shows a skeleton and no heading while its record loads", () => {
    const { container } = render(<PageHeader title="" loading />);
    expect(screen.queryByRole("heading")).toBeNull();
    expect(container.querySelector('[aria-busy="true"] .animate-pulse')).not.toBeNull();
  });

  it("offers the further actions as buttons and, for a phone, in a menu", () => {
    const remove = vi.fn();
    render(<PageHeader title="Acme" secondary={[{ label: "Delete", danger: true, onSelect: remove }]} />);
    expect(screen.getAllByRole("button").map((b) => b.getAttribute("aria-label") ?? b.textContent)).toEqual(["Delete", "More actions"]);
    fireEvent.click(screen.getByRole("button", { name: "More actions" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Delete" }));
    expect(remove).toHaveBeenCalledTimes(1);
  });
});
