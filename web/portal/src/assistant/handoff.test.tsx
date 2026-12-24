// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Handoff } from "./Handoff";

const page = { kind: "page" as const, page: "/t/t1/sso", label: "Single sign-on", why: "secret" as const, prefill: true };

afterEach(cleanup);

describe("a handoff", () => {
  it("of a conversation that read the organisation's data says so, and opens the page without values", () => {
    const go = vi.fn();
    render(<Handoff handoff={{ ...page, fields: {}, tainted: true }} tid="t1" go={go} />);
    expect(screen.getByText(/came after reading content from your organisation's data/)).toBeTruthy();
    expect(screen.queryByText(/Filled in for you/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Open Single sign-on" }));
    expect(go).toHaveBeenCalledWith("/t/t1/sso", { connect: true });
  });

  it("of any other conversation carries no warning", () => {
    render(<Handoff handoff={{ ...page, fields: { name: "Company sign-in" } }} tid="t1" go={vi.fn()} />);
    expect(screen.getByText("Filled in for you: Name")).toBeTruthy();
    expect(screen.queryByText(/came after reading content/)).toBeNull();
  });
});
