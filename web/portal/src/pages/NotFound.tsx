// SPDX-License-Identifier: Apache-2.0
import { Link } from "@tanstack/react-router";
import { Illustration } from "../ui";

/** A full-page empty state whose title is the page's heading, so that the words are there once. */
export function NotFoundPage() {
  return (
    <div className="flex flex-col items-center justify-center gap-2 rounded-md border border-border bg-bg-elevated px-6 py-16 text-center shadow-soft">
      <Illustration kind="list" className="mb-2 text-fg-subtle" />
      <h1 className="text-display text-fg">Page not found</h1>
      <p className="max-w-sm text-body text-fg-muted">The address may be mistyped, or the page has moved.</p>
      <Link to="/" className="mt-2 rounded-sm text-body text-accent-text hover:underline">
        Go to the portal home
      </Link>
    </div>
  );
}
