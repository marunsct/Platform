// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Badge } from "./Badge";
import { StatusBadge } from "./StatusBadge";

describe("Badge", () => {
  it("shows its words in the tone's colours", () => {
    render(<Badge tone="accent">owner</Badge>);
    expect(screen.getByText("owner").className).toContain("text-accent-text");
  });
});

describe("StatusBadge", () => {
  it("says the status in words with an icon, never by colour alone", () => {
    render(<StatusBadge kind="tenant" status="pending_deletion" />);
    const badge = screen.getByText("pending deletion");
    expect(badge.textContent).toBe("pending deletion");
    expect(badge.querySelector("svg[aria-hidden]")).not.toBeNull();
  });

  it("tells apart the states that are not active", () => {
    const { container } = render(
      <>
        <StatusBadge kind="tenant" status="suspended" />
        <StatusBadge kind="tenant" status="pending_deletion" />
        <StatusBadge kind="tenant" status="deleted" />
      </>,
    );
    expect(new Set([...container.querySelectorAll("svg")].map((s) => s.getAttribute("class"))).size).toBe(3);
  });

  it("shows a status it does not know, and takes other words", () => {
    render(
      <>
        <StatusBadge kind="webhook" status="something_new" />
        <StatusBadge kind="app" status="enabled" label="on" />
      </>,
    );
    expect(screen.getByText("something new")).not.toBeNull();
    expect(screen.getByText("on")).not.toBeNull();
  });
});
