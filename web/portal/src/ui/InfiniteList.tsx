// SPDX-License-Identifier: Apache-2.0
// A list the server gives page by page: loading, error, empty, "Load more", and the previous rows kept while a filter
// change loads (give the query placeholderData: keepPreviousData).
import type { ReactNode } from "react";
import { CircleAlert } from "lucide-react";
import { Button } from "./Button";
import { cx } from "./cx";
import { EmptyState } from "./EmptyState";
import { TableSkeleton } from "./Skeletons";
import { t } from "../i18n";

/** What InfiniteList needs of the result of useInfiniteQuery. */
export interface PagedQuery<D> {
  data: D | undefined;
  error: unknown;
  isPending: boolean;
  isError: boolean;
  isPlaceholderData?: boolean;
  hasNextPage: boolean;
  isFetchingNextPage: boolean;
  fetchNextPage: () => unknown;
  refetch: () => unknown;
}

export function InfiniteList<D, T>({
  query,
  items,
  children,
  empty,
  skeleton,
  renderError,
}: {
  query: PagedQuery<D>;
  items: (data: D) => T[];
  children: (items: T[]) => ReactNode;
  empty: ReactNode;
  skeleton?: ReactNode;
  /** The failure of the first load. */
  renderError?: (error: unknown, retry: () => void) => ReactNode;
}) {
  const retry = () => void query.refetch();
  if (query.isPending) return <>{skeleton ?? <TableSkeleton columns={4} />}</>;
  if (query.data === undefined) {
    return (
      <>
        {renderError ? (
          renderError(query.error, retry)
        ) : (
          <EmptyState icon={<CircleAlert />} title={t("Couldn't load this")} action={<Button onClick={retry}>{t("Try again")}</Button>}>
            {query.error instanceof Error ? query.error.message : null}
          </EmptyState>
        )}
      </>
    );
  }
  const all = items(query.data);
  return (
    // what is shown belongs to the filter before: it stays, marked as being replaced
    <div aria-busy={query.isPlaceholderData || undefined} className={cx("transition-opacity", query.isPlaceholderData && "opacity-60")}>
      {all.length ? children(all) : empty}
      {query.hasNextPage ? (
        <div className="mt-3 flex justify-center">
          <Button loading={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
            {t("Load more")}
          </Button>
        </div>
      ) : null}
      {query.isError ? <p className="mt-3 text-center text-small text-danger">{t("Couldn't load more. Try again.")}</p> : null}
    </div>
  );
}
