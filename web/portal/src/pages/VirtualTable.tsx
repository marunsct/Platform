// SPDX-License-Identifier: Apache-2.0
// The kit's DataTable for a list too long to render whole: the same table, with only the rows near the window in it.
// The rows above and below are stood in for by one empty row each, of their height.
import { useLayoutEffect, useRef, useState } from "react";
import { useWindowVirtualizer } from "@tanstack/react-virtual";
import { Button, cx, Table, Td, Th, THead, type Column, type RowAction } from "../ui";

/** Above this many rows a list is virtualised. */
export const VIRTUAL_ABOVE = 200;
const ROW = 45;

export function VirtualTable<T>({ label, columns, rows, rowKey, actions }: { label: string; columns: Column<T>[]; rows: T[]; rowKey: (row: T) => string; actions?: (row: T) => RowAction[] }) {
  const box = useRef<HTMLDivElement>(null);
  const [top, setTop] = useState(0);
  useLayoutEffect(() => {
    if (box.current) setTop(box.current.getBoundingClientRect().top + window.scrollY);
  }, []);
  const virtual = useWindowVirtualizer({
    count: rows.length,
    estimateSize: () => ROW,
    // a browser without layout says 0: the estimate then
    measureElement: (el) => el.getBoundingClientRect().height || ROW,
    getItemKey: (i) => rowKey(rows[i]!),
    overscan: 10,
    scrollMargin: top,
  });
  const items = virtual.getVirtualItems();
  const before = items.length ? items[0]!.start - top : 0;
  const after = items.length ? virtual.getTotalSize() - (items.at(-1)!.end - top) : 0;
  const space = (height: number) =>
    height > 0 ? (
      <tr aria-hidden="true" role="presentation">
        <td colSpan={columns.length + 1} style={{ height, padding: 0 }} />
      </tr>
    ) : null;
  return (
    <div ref={box}>
      <Table label={label} stacked>
        <THead>
          <tr role="row">
            {columns.map((c) => (
              <Th key={c.id} role="columnheader" className={cx(c.align === "right" && "text-right", c.className)}>
                {c.header}
              </Th>
            ))}
            {actions ? <Th role="columnheader" aria-label="Actions" /> : null}
          </tr>
        </THead>
        <tbody role="rowgroup">
          {space(before)}
          {items.map((item) => {
            const row = rows[item.index]!;
            return (
              <tr key={item.key} role="row" data-index={item.index} ref={virtual.measureElement} className="border-b border-border last:border-b-0 hover:bg-bg-subtle">
                {columns.map((c) => (
                  <Td
                    key={c.id}
                    role="cell"
                    data-title={c.priority === 1 ? "" : undefined}
                    data-label={c.priority === 1 ? undefined : (c.label ?? (typeof c.header === "string" ? c.header : undefined))}
                    className={cx(c.align === "right" && "text-right", c.className)}
                  >
                    {c.cell(row)}
                  </Td>
                ))}
                {actions ? (
                  <Td role="cell" data-actions="" className="text-right whitespace-nowrap">
                    {actions(row).map((a) => (
                      <Button key={a.label} size="sm" variant={a.danger ? "danger-ghost" : "ghost"} disabled={a.disabled} loading={a.loading} onClick={a.onSelect}>
                        {a.label}
                      </Button>
                    ))}
                  </Td>
                ) : null}
              </tr>
            );
          })}
          {space(after)}
        </tbody>
      </Table>
    </div>
  );
}
