// SPDX-License-Identifier: Apache-2.0
// Answers /auth/*, renews the session, and keeps people out of the pages they may not open.
import { signIn } from "./lib/sign-in";

export const proxy = signIn.nextMiddleware({
  protect: [
    { path: "/notes/:path*", permission: "note.read" },
    { path: "/admin/:path*", permission: "note.write", stepUp: true },
  ],
});

export const config = { matcher: ["/((?!_next/static|_next/image|healthz).*)"] };
