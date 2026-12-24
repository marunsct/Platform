// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Back from signing in with a sign-up link: the join, and where the person goes after it.
import { screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { leaveFor } from "../app/portalAddress";
import { renderPortal, signedIn, type Role } from "../test/harness";

vi.mock("../app/portalAddress", async (original) => ({ ...(await original<typeof import("../app/portalAddress")>()), leaveFor: vi.fn() }));

const preview = { tenant_name: "Acme", email_verification: "required", allowed_email_domains: [], social: [], registration: true };
const own = { mode: "external", url: "https://apps.acme.test/apps" };

/** The person chose a way in on the join page and is back, signed in, as a new `role` of Acme. */
function joinAs(role: Role, portal?: typeof own) {
  sessionStorage.setItem("matura.portal.signup", "code-1");
  sessionStorage.setItem("matura.portal.signup.intent", "code-1");
  const base = signedIn(null);
  let joined = false;
  const tenant = { id: "t1", slug: "acme", name: "Acme", kind: "company", status: "active", plan: null, data_mode_default: "shared", version: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" };
  renderPortal("/join", {
    ...base,
    ...signedIn(role),
    "GET /v1/me/tenants": () => ({ body: { items: joined ? [{ ...tenant, tenant_role: role, ...(portal ? { portal } : {}) }] : [] } }),
    "GET /signup/preview": { body: preview },
    "POST /v1/signup:join": () => {
      joined = true;
      return { body: { tenant: { id: "t1", name: "Acme" } } };
    },
  });
}

afterEach(() => {
  sessionStorage.clear();
  vi.mocked(leaveFor).mockClear();
});

describe("after joining with a sign-up link", () => {
  it("a member of an organisation that sends members to its own portal goes there", async () => {
    joinAs("member", own);
    await waitFor(() => expect(leaveFor).toHaveBeenCalledWith("https://apps.acme.test/apps"));
  });

  it("a member goes to the organisation's home when it has no portal of its own", async () => {
    joinAs("member");
    await screen.findByRole("heading", { name: "Acme" });
    expect(leaveFor).not.toHaveBeenCalled();
  });

  it("an admin goes to the organisation's home, not to its own portal", async () => {
    joinAs("admin", own);
    await screen.findByRole("heading", { name: "Acme" });
    expect(leaveFor).not.toHaveBeenCalled();
  });
});
