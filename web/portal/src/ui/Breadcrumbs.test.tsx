// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Breadcrumbs } from "./Breadcrumbs";

describe("Breadcrumbs", () => {
  it("is a named navigation whose last step is the current page and no link", () => {
    const link = (href: string) => (p: { className: string; children: string }) => <a href={href} {...p} />;
    render(<Breadcrumbs items={[{ label: "Acme", link: link("/t") }, { label: "Members", link: link("/m") }]} />);
    expect(screen.getByRole("navigation", { name: "Breadcrumb" })).not.toBeNull();
    expect(screen.getAllByRole("link").map((a) => a.textContent)).toEqual(["Acme"]);
    expect(screen.getByText("Members").getAttribute("aria-current")).toBe("page");
  });
});
