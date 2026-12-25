// SPDX-License-Identifier: Apache-2.0
import { signIn } from "../../../lib/sign-in";
import { notesOf } from "../../../lib/notes";

// with the session, or Authorization: Bearer from a script or an agent
export const GET = signIn.withSession((request, { principal }) => Response.json(
  { organisation: principal.tenantId, items: notesOf(principal.tenantId!) }, { headers: { "cache-control": "no-store" } },
), { permission: "note.read", bearer: true });
