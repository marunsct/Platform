// SPDX-License-Identifier: Apache-2.0
// The frame of an organisation's portal for its members, /o/<name> (docs/review/2026-11-30-portals-roles-linking.md
// §1.2, screens U1 and U2). Shell.tsx chooses it for the /o/… addresses. What it draws is a chunk of its own
// (UserFrame.tsx), so that the admin pages do not carry it.
import { lazy, Suspense } from "react";
import { LoadingRows } from "./states";

const UserFrame = lazy(() => import("./UserFrame"));

export function UserShell() {
  return (
    <Suspense
      fallback={
        <div className="mx-auto w-full max-w-content px-(--gutter) py-8">
          <LoadingRows rows={2} />
        </div>
      }
    >
      <UserFrame />
    </Suspense>
  );
}
