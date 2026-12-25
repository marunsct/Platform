// SPDX-License-Identifier: Apache-2.0
// A table from column definitions. It is a real <table> with one tbody row per record; below 640 px the same rows are
// shown as stacked cards of names and values (styles.css, .stacked), so a phone loses no fact.
import { useId, useState, type ReactNode } from "react";
import { ArrowDown, ArrowUp, ChevronsUpDown, Ellipsis } from "lucide-react";
import { Button } from "./Button";
import { cx } from "./cx";
import { Menu, MenuItem } from "./Menu";
import { TableSkeleton } from "./Skeletons";
import { Table, Td, Th, THead, Tr } from "./Table";
import { t } from "../i18n";

export interface Column<T> {
  id: string;
  header: ReactNode;
  /** The name beside the value on a phone, when the header is not text. */
  label?: string;
  cell: (row: T) => ReactNode;
  /** 1 names the record: on a phone it heads the card. The others are listed under it by name. */
  priority?: 1 | 2 | 3;
  align?: "right";
  className?: string;
  /** For data that is all here: makes the column sortable. */
  sort?: (a: T, b: T) => number;
}

export interface RowAction {
  label: string;
  onSelect: () => void;
  icon?: ReactNode;
  danger?: boolean;
  disabled?: boolean;
  loading?: boolean;
}

export interface DataTableProps<T> {
  /** The table's name. */
  label: string;
  columns: Column<T>[];
  rows: T[];
  rowKey: (row: T) => string;
  /** What the record is called, in the name of its "More" menu. */
  rowName?: (row: T) => string;
  actions?: (row: T) => RowAction[];
  /** How many actions are buttons in the row; the rest are in its "More" menu. */
  inlineActions?: number;
  loading?: boolean;
  /** Shown instead of the table when there is no row. */
  empty?: ReactNode;
  /** The table scrolls within the window and its header stays. */
  stickyHeader?: boolean;
  className?: string;
}

export function DataTable<T>({ label, columns, rows, rowKey, rowName, actions, inlineActions = 1, loading, empty, stickyHeader, className }: DataTableProps<T>) {
  const id = useId();
  const [sorted, setSorted] = useState<{ column: string; down: boolean } | null>(null);
  if (loading) return <TableSkeleton columns={[...columns.map((c) => c.header), ...(actions ? [""] : [])]} />;
  if (!rows.length && empty) return <>{empty}</>;
  const by = sorted && columns.find((c) => c.id === sorted.column)?.sort;
  const shown = by ? [...rows].sort((a, b) => (sorted.down ? by(b, a) : by(a, b))) : rows;
  // up, then down, then the order the rows came in
  const next = (column: string) => setSorted((s) => (s?.column !== column ? { column, down: false } : s.down ? null : { column, down: true }));
  return (
    <Table label={label} className={cx(stickyHeader && "max-h-[70dvh] overflow-y-auto", className)} stacked>
      <THead className={stickyHeader ? "sticky top-0 z-10" : undefined}>
        <tr role="row">
          {columns.map((c) => {
            const state = sorted?.column === c.id ? (sorted.down ? "descending" : "ascending") : undefined;
            const Arrow = state === "ascending" ? ArrowUp : state === "descending" ? ArrowDown : ChevronsUpDown;
            return (
              <Th key={c.id} role="columnheader" aria-sort={state} className={cx(c.align === "right" && "text-right", c.className)}>
                {c.sort ? (
                  <button type="button" onClick={() => next(c.id)} className="inline-flex items-center gap-1 rounded-sm font-medium hover:text-fg">
                    {c.header}
                    <Arrow aria-hidden className="size-3" />
                  </button>
                ) : (
                  c.header
                )}
              </Th>
            );
          })}
          {actions ? <Th role="columnheader" aria-label={t("Actions")} /> : null}
        </tr>
      </THead>
      <tbody role="rowgroup">
        {shown.map((row) => {
          const key = rowKey(row);
          const all = actions?.(row) ?? [];
          const inline = all.slice(0, inlineActions);
          const more = all.slice(inlineActions);
          const title = columns.find((c) => c.priority === 1)?.id;
          return (
            <Tr key={key} role="row">
              {columns.map((c) => (
                <Td
                  key={c.id}
                  role="cell"
                  id={c.id === title ? `${id}-${key}` : undefined}
                  data-title={c.priority === 1 ? "" : undefined}
                  data-label={c.priority === 1 ? undefined : (c.label ?? (typeof c.header === "string" ? c.header : undefined))}
                  className={cx(c.align === "right" && "text-right", c.className)}
                >
                  {c.cell(row)}
                </Td>
              ))}
              {actions ? (
                <Td role="cell" data-actions="" className="text-right whitespace-nowrap">
                  {inline.map((a) => (
                    <Button
                      key={a.label}
                      size="sm"
                      variant={a.danger ? "danger-ghost" : "ghost"}
                      icon={a.icon}
                      disabled={a.disabled}
                      loading={a.loading}
                      // which record it is about, for a screen reader that hears the button out of its row
                      aria-describedby={title ? `${id}-${key}` : undefined}
                      onClick={a.onSelect}
                    >
                      {a.label}
                    </Button>
                  ))}
                  {more.length ? (
                    <Menu
                      align="end"
                      className="inline-block"
                      trigger={({ open, toggle }) => (
                        <Button
                          size="sm"
                          variant="ghost"
                          className="px-1.5"
                          aria-label={rowName ? t("More actions for {name}", { name: rowName(row) }) : t("More actions")}
                          aria-haspopup="menu"
                          aria-expanded={open}
                          onClick={toggle}
                          icon={<Ellipsis aria-hidden className="size-4" />}
                        />
                      )}
                    >
                      {(close) =>
                        more.map((a) => (
                          <MenuItem
                            key={a.label}
                            icon={a.icon}
                            danger={a.danger}
                            disabled={a.disabled || a.loading}
                            onSelect={() => {
                              close();
                              a.onSelect();
                            }}
                          >
                            {a.label}
                          </MenuItem>
                        ))
                      }
                    </Menu>
                  ) : null}
                </Td>
              ) : null}
            </Tr>
          );
        })}
      </tbody>
    </Table>
  );
}
