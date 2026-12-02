// SPDX-License-Identifier: Apache-2.0
// What is shown before there is a portal: the shell's outline while it starts or leaves to sign in, and why it could
// not start.
import type { ReactNode } from "react";
import { PRODUCT } from "./title";
import { Button, Spinner } from "../ui";

function Mark({ product, className }: { product: string; className: string }) {
  return (
    <div className="flex items-center gap-2">
      <span aria-hidden className={`inline-flex size-6 items-center justify-center rounded-sm text-caption font-bold ${className}`}>
        {product.slice(0, 1).toUpperCase()}
      </span>
      <span className="text-body font-semibold">{product}</span>
    </div>
  );
}

/** The rail and an empty canvas, so that the shell arrives where its outline was. */
export function StartScreen({ label, text, product = PRODUCT }: { label: string; text?: string; product?: string }) {
  return (
    <div className="flex min-h-dvh">
      <div data-rail className="hidden w-(--rail-width) shrink-0 bg-rail-bg px-4 py-3 text-rail-fg md:block">
        <Mark product={product} className="bg-rail-fg text-rail-bg" />
      </div>
      <main className="flex flex-1 flex-col">
        <div className="h-12 shrink-0 border-b border-border bg-bg-elevated" />
        <div className="flex flex-1 flex-col items-center justify-center gap-3 px-4 text-center text-body text-fg-muted">
          <Spinner label={label} />
          {text}
        </div>
      </main>
    </div>
  );
}

export function StartupProblem({ title, detail, action, product = PRODUCT }: { title: string; detail: ReactNode; action?: { label: string; run: () => void }; product?: string }) {
  return (
    <main className="flex min-h-dvh flex-col items-center justify-center gap-6 px-4 py-10">
      <Mark product={product} className="bg-fg text-bg" />
      <div className="flex w-full max-w-md flex-col items-center gap-3 rounded-lg bg-bg-elevated p-6 text-center shadow-2">
        <h1 className="text-display text-fg">{title}</h1>
        <p className="text-body break-words text-fg-muted">{detail}</p>
        {action ? (
          <Button variant="primary" onClick={action.run}>
            {action.label}
          </Button>
        ) : null}
      </div>
    </main>
  );
}
