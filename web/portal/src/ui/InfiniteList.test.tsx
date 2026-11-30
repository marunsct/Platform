// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { InfiniteList, type PagedQuery } from "./InfiniteList";

const query = (over: Partial<PagedQuery<string[]>>): PagedQuery<string[]> => ({
  data: undefined,
  error: null,
  isPending: false,
  isError: false,
  hasNextPage: false,
  isFetchingNextPage: false,
  fetchNextPage: vi.fn(),
  refetch: vi.fn(),
  ...over,
});
const list = (q: PagedQuery<string[]>) => (
  <InfiniteList query={q} items={(d) => d} empty={<p>No tenants yet</p>}>
    {(items) => <p>{items.join(",")}</p>}
  </InfiniteList>
);

describe("InfiniteList", () => {
  it("shows a skeleton, then the failure with a retry", () => {
    const { container, rerender } = render(list(query({ isPending: true })));
    expect(container.querySelector('[aria-busy="true"] .animate-pulse')).not.toBeNull();
    const failed = query({ isError: true, error: new Error("No answer.") });
    rerender(list(failed));
    expect(screen.getByText("Couldn't load this")).not.toBeNull();
    expect(screen.getByText("No answer.")).not.toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(failed.refetch).toHaveBeenCalled();
  });

  it("shows the empty state, and the items with Load more", () => {
    const { rerender } = render(list(query({ data: [] })));
    expect(screen.getByText("No tenants yet")).not.toBeNull();
    const more = query({ data: ["a", "b"], hasNextPage: true });
    rerender(list(more));
    expect(screen.getByText("a,b")).not.toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Load more" }));
    expect(more.fetchNextPage).toHaveBeenCalled();
  });

  it("keeps the rows while a filter change loads, and when a further page fails", () => {
    const { container, rerender } = render(list(query({ data: ["a"], isPlaceholderData: true })));
    expect(screen.getByText("a")).not.toBeNull();
    expect(container.firstElementChild!.getAttribute("aria-busy")).toBe("true");
    rerender(list(query({ data: ["a"], isError: true })));
    expect(screen.getByText("a")).not.toBeNull();
    expect(screen.getByText("Couldn't load more. Try again.")).not.toBeNull();
  });
});
