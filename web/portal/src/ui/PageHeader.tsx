// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import { Ellipsis } from "lucide-react";
import { Button } from "./Button";
import type { RowAction } from "./DataTable";
import { Menu, MenuItem } from "./Menu";
import { HeaderSkeleton } from "./Skeletons";
import { useDocumentTitle } from "./title";
import { t } from "../i18n";

export function PageHeader({
  title,
  description,
  actions,
  secondary,
  documentTitle,
  loading,
}: {
  title: string;
  /** A line of status or description. */
  description?: ReactNode;
  actions?: ReactNode;
  /** Further actions: buttons beside the others, and on a phone one "More actions" menu. */
  secondary?: RowAction[];
  /** The page's name in the browser tab, when it is not the title. */
  documentTitle?: string;
  /** While the record the page is about loads: a skeleton instead of the heading. */
  loading?: boolean;
}) {
  useDocumentTitle(loading ? documentTitle : (documentTitle ?? title));
  if (loading) return <HeaderSkeleton />;
  return (
    <div className="mb-6 flex flex-wrap items-end justify-between gap-x-4 gap-y-3">
      <div className="min-w-0">
        <h1 className="text-title break-words text-fg">{title}</h1>
        {description ? <div className="mt-1 text-body wrap-anywhere text-fg-muted">{description}</div> : null}
      </div>
      {actions || secondary?.length ? (
        <div className="flex flex-wrap items-center gap-2">
          {secondary?.map((a) => (
            <Button key={a.label} className="max-sm:hidden" variant={a.danger ? "danger-ghost" : "secondary"} icon={a.icon} disabled={a.disabled} loading={a.loading} onClick={a.onSelect}>
              {a.label}
            </Button>
          ))}
          {actions}
          {secondary?.length ? (
            <Menu
              align="end"
              className="sm:hidden"
              trigger={({ open, toggle }) => (
                <Button aria-label={t("More actions")} aria-haspopup="menu" aria-expanded={open} onClick={toggle} className="px-2" icon={<Ellipsis aria-hidden className="size-4" />} />
              )}
            >
              {(close) =>
                secondary.map((a) => (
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
        </div>
      ) : null}
    </div>
  );
}
