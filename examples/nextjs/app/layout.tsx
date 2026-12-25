// SPDX-License-Identifier: Apache-2.0
import type { Metadata } from "next";
import type { ReactNode } from "react";
import { MaturaProvider, OrganisationSwitcher, SignedIn, SignedOut, SignInButton, UserMenu } from "@matura/react";
import "@matura/react/styles.css";
import "./app.css";

export const metadata: Metadata = { title: "Notes", icons: "data:," };

export default function Layout({ children }: { children: ReactNode }) {
  return (
    <html lang="en">
      <body>
        <MaturaProvider>
          <header>
            <a href="/">Notes</a>
            <SignedOut><SignInButton returnTo="/notes" /></SignedOut>
            <SignedIn><OrganisationSwitcher returnTo="/notes" /><UserMenu /></SignedIn>
          </header>
          <main>{children}</main>
        </MaturaProvider>
      </body>
    </html>
  );
}
