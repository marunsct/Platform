// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { DataTable, type Column } from "./DataTable";

interface Row { id: string; name: string; members: number }
const rows: Row[] = [
  { id: "2", name: "Beta", members: 5 },
  { id: "1", name: "Acme", members: 9 },
];
const columns: Column<Row>[] = [
  { id: "name", header: "Name", priority: 1, cell: (r) => r.name, sort: (a, b) => a.name.localeCompare(b.name) },
  { id: "members", header: "Members", align: "right", cell: (r) => r.members },
];
const names = () => screen.getAllByRole("row").slice(1).map((r) => within(r).getAllByRole("cell")[0]!.textContent);

describe("DataTable", () => {
  it("is a named table with a row per record, whose cells carry the column's name for a phone", () => {
    const { container } = render(<DataTable label="Tenants" columns={columns} rows={rows} rowKey={(r) => r.id} />);
    expect(screen.getByRole("table", { name: "Tenants" }).className).toContain("stacked");
    expect(container.querySelectorAll("tbody tr")).toHaveLength(2);
    expect(screen.getByRole("row", { name: "Beta 5" })).not.toBeNull();
    const cells = container.querySelectorAll("tbody tr:first-child td");
    expect([cells[0]!.hasAttribute("data-title"), cells[0]!.getAttribute("data-label"), cells[1]!.getAttribute("data-label")]).toEqual([true, null, "Members"]);
  });

  it("sorts up, down and back from a header button, and says which way", () => {
    render(<DataTable label="Tenants" columns={columns} rows={rows} rowKey={(r) => r.id} />);
    const header = screen.getByRole("columnheader", { name: "Name" });
    const press = () => fireEvent.click(within(header).getByRole("button", { name: "Name" }));
    press();
    expect([names(), header.getAttribute("aria-sort")]).toEqual([["Acme", "Beta"], "ascending"]);
    press();
    expect([names(), header.getAttribute("aria-sort")]).toEqual([["Beta", "Acme"], "descending"]);
    press();
    expect([names(), header.getAttribute("aria-sort")]).toEqual([["Beta", "Acme"], null]);
  });

  it("shows the first action in the row and the rest in a menu named with the record", () => {
    const test = vi.fn();
    const remove = vi.fn();
    render(
      <DataTable
        label="Services"
        columns={columns}
        rows={rows}
        rowKey={(r) => r.id}
        rowName={(r) => r.name}
        actions={() => [{ label: "Test", onSelect: test }, { label: "Remove", danger: true, onSelect: remove }]}
      />,
    );
    const row = screen.getAllByRole("row")[1]!;
    const first = within(row).getByRole("button", { name: "Test" });
    expect(document.getElementById(first.getAttribute("aria-describedby")!)!.textContent).toBe("Beta");
    fireEvent.click(first);
    expect(test).toHaveBeenCalled();
    expect(within(row).queryByText("Remove")).toBeNull();
    fireEvent.click(within(row).getByRole("button", { name: "More actions for Beta" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Remove" }));
    expect(remove).toHaveBeenCalled();
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("shows a skeleton with the same columns while loading, and the empty state without rows", () => {
    const { container, rerender } = render(<DataTable label="Tenants" columns={columns} rows={[]} rowKey={(r) => r.id} loading empty={<p>No tenants yet</p>} />);
    expect(container.querySelector('[aria-busy="true"] .animate-pulse')).not.toBeNull();
    expect([...container.querySelectorAll("th")].map((h) => h.textContent)).toEqual(["Name", "Members"]);
    rerender(<DataTable label="Tenants" columns={columns} rows={[]} rowKey={(r) => r.id} empty={<p>No tenants yet</p>} />);
    expect(screen.getByText("No tenants yet")).not.toBeNull();
    expect(screen.queryByRole("table")).toBeNull();
  });
});
