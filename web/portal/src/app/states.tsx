// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import type { UseQueryResult } from "@tanstack/react-query";
import { CircleAlert, Lock } from "lucide-react";
import { ApiError } from "../lib/api";
import { errorText, forbiddenMessage, needsAdmin, SECOND_FACTOR } from "../lib/errors";
import { StepUpButton } from "./SecondFactor";
import { Button, EmptyState, Skeleton } from "../ui";
import { locale, t } from "../i18n";

// these three are parts of the UI kit; pages that import them from here keep working
export { Avatar, Card, PageHeader } from "../ui";

export function LoadingRows({ rows = 4 }: { rows?: number }) {
  return (
    <div className="flex flex-col gap-3 rounded-md border border-border bg-bg-elevated p-4" role="status" aria-busy="true" aria-label={t("Loading")}>
      {Array.from({ length: rows }, (_, i) => (
        <div key={i} className="flex items-center gap-3">
          <Skeleton className="size-7 rounded-full" />
          <Skeleton className="h-3.5 w-1/3" />
          <Skeleton className="ml-auto h-3.5 w-20" />
        </div>
      ))}
    </div>
  );
}

export function NeedAdmin({ what }: { what: string }) {
  return (
    <EmptyState icon={<Lock />} title={t("You need admin access")} ask="error">
      {t("Only owners and admins of this organisation can {what}. Ask one of them to change your role if you need it.", { what })}
    </EmptyState>
  );
}

/** A 403: "you need admin access" when the role is too low, else the reason. */
export function Forbidden({ error, what }: { error: ApiError; what: string }) {
  if (needsAdmin(error)) return <NeedAdmin what={what} />;
  const { title, text } = forbiddenMessage(error);
  return (
    <EmptyState icon={<Lock />} title={title} ask="error" action={error.code === SECOND_FACTOR ? <StepUpButton /> : undefined}>
      {text}
    </EmptyState>
  );
}

export function ErrorState({ error, onRetry, extra }: { error: unknown; onRetry?: () => void; extra?: ReactNode }) {
  const msg = error instanceof Error ? errorText(error) : t("Something went wrong.");
  const stepUp = error instanceof ApiError && error.code === SECOND_FACTOR;
  return (
    <EmptyState
      icon={<CircleAlert />}
      ask="error"
      title={error instanceof ApiError && error.notFound ? t("Not found") : t("Couldn't load this")}
      action={
        onRetry || extra || stepUp ? (
          <div className="flex gap-2">
            {stepUp ? <StepUpButton /> : null}
            {onRetry ? <Button onClick={onRetry}>{t("Try again")}</Button> : null}
            {extra}
          </div>
        ) : undefined
      }
    >
      {error instanceof ApiError && error.notFound ? t("It may have been removed, or you are not a member of this organisation.") : msg}
    </EmptyState>
  );
}

/** Renders loading, error (403 as "you need admin") and success states of one query. */
export function QueryView<T>({ query, children, forbidden = "see this", rows }: { query: UseQueryResult<T>; children: (data: T) => ReactNode; forbidden?: string; rows?: number }) {
  if (query.isPending) return <LoadingRows rows={rows} />;
  if (query.isError) {
    if (query.error instanceof ApiError && query.error.forbidden) return <Forbidden error={query.error} what={forbidden} />;
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  }
  return <>{children(query.data)}</>;
}

export { errorText };

export function formatDate(iso: string | null | undefined): string {
  if (!iso) return "—";
  return new Date(iso).toLocaleDateString(locale, { year: "numeric", month: "short", day: "numeric" });
}

/** The date and the time of day. */
export function formatDateTime(iso: string): string {
  return new Date(iso).toLocaleString(locale, { dateStyle: "medium", timeStyle: "short" });
}

export function relative(iso: string): string {
  const diff = new Date(iso).getTime() - Date.now();
  const abs = Math.abs(diff);
  const rtf = new Intl.RelativeTimeFormat(locale, { numeric: "auto" });
  if (abs < 3_600_000) return rtf.format(Math.round(diff / 60_000), "minute");
  if (abs < 86_400_000) return rtf.format(Math.round(diff / 3_600_000), "hour");
  return rtf.format(Math.round(diff / 86_400_000), "day");
}
