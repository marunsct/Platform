// SPDX-License-Identifier: Apache-2.0
"use client";

import { useEffect } from "react";
import { useUser } from "@matura/react";

/** In place of a page that failed. A refused action ends here too, such as one sent after the session was over. */
export default function Failed() {
  const { status, refresh } = useUser();
  useEffect(() => void refresh(), [refresh]); // the session may be another than when the page was opened
  return (
    <>
      <h1>That did not work</h1>
      <p>{status === "signed-out" ? "You have been signed out." : "Something went wrong, or your role has changed."} Nothing was saved.</p>
      <p><a href="/notes">Open your notes again</a></p>
    </>
  );
}
