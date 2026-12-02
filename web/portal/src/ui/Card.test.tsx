// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Card, Section } from "./Card";

describe("Card", () => {
  it("is a surface that takes further classes", () => {
    render(<Card className="p-4">content</Card>);
    expect(screen.getByText("content").className).toMatch(/rounded-md.*p-4/);
  });
});

describe("Section", () => {
  it("is a region named by its title, with a heading, a description and an action", () => {
    render(
      <Section title="Secrets" description="What the app signs in with" action={<button>New secret</button>}>
        list
      </Section>,
    );
    expect(screen.getByRole("region", { name: "Secrets" }).textContent).toContain("list");
    expect(screen.getByRole("heading", { level: 2, name: "Secrets" })).not.toBeNull();
    expect(screen.getByRole("button", { name: "New secret" })).not.toBeNull();
  });

  it("takes another name for the region", () => {
    render(<Section title="Your apps" label="Apps" />);
    expect(screen.getByRole("region", { name: "Apps" })).not.toBeNull();
  });
});
