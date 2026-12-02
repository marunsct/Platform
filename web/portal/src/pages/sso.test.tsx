// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn } from "../test/harness";

const domain = { domain: "acme.test", verified: false, verified_at: null, record_name: "_matura-challenge.acme.test", record_value: "matura-verification=x" };

describe("checking a domain", () => {
  it("treats domain-not-verified as 'not yet' and shows the new last error", async () => {
    let lastError = "old error";
    renderPortal("/t/t1/sso", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/domains": () => ({ body: { items: [{ ...domain, last_error: lastError }] } }),
      "POST /v1/tenants/t1/domains/acme.test:verify": () => {
        lastError = "no TXT record found";
        return problem(422, "domain-not-verified", "no TXT record at _matura-challenge.acme.test");
      },
    });
    await screen.findByText("old error");
    fireEvent.click(screen.getByRole("button", { name: "Check now" }));
    await screen.findByText("acme.test is not verified yet");
    await screen.findByText("no TXT record found");
    expect(screen.queryByText("Couldn't check the domain")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("still reports other failures as errors", async () => {
    renderPortal("/t/t1/sso", {
      ...signedIn("owner"),
      "GET /v1/tenants/t1/domains": { body: { items: [domain] } },
      "POST /v1/tenants/t1/domains/acme.test:verify": problem(500, "internal", "something broke"),
    });
    fireEvent.click(await screen.findByRole("button", { name: "Check now" }));
    await screen.findByText("Couldn't check the domain");
    await screen.findByText("something broke");
  });
});

describe("the identity provider", () => {
  const routes = (role: "owner" | "admin") => ({
    ...signedIn(role),
    "GET /v1/tenants/t1/domains": { body: { items: [] } },
    "GET /v1/tenants/t1/sso": problem(404, "not-found", "not found"),
  });

  it("can be connected by an owner", async () => {
    renderPortal("/t/t1/sso", routes("owner"));
    await screen.findByRole("button", { name: "Connect an identity provider" });
    expect(screen.queryByText(/Only owners can connect/)).toBeNull();
  });

  it("is not offered to an admin, who still manages domains", async () => {
    renderPortal("/t/t1/sso", routes("admin"));
    await screen.findByText("Not connected");
    await screen.findByText(/Only owners can connect/);
    await screen.findByRole("button", { name: "Add domain" });
    expect(screen.queryByRole("button", { name: "Connect an identity provider" })).toBeNull();
  });
});

describe("removing a domain", () => {
  const verified = { domain: "acme.com", verified: true, verified_at: "2026-01-01T00:00:00Z", record_name: "_matura-challenge.acme.com", record_value: "v", last_error: null };
  const pending = { ...verified, domain: "typo.test", verified: false, verified_at: null };

  it.each([
    ["owner", 2],
    ["admin", 1],
  ] as const)("is offered to an %s for %i of a verified and an unverified one", async (role, n) => {
    renderPortal("/t/t1/sso", {
      ...signedIn(role),
      "GET /v1/tenants/t1/domains": { body: { items: [verified, pending] } },
      "GET /v1/tenants/t1/sso": problem(404, "not-found", "not found"),
    });
    await screen.findByText("acme.com");
    await waitFor(() => expect(screen.getAllByRole("button", { name: "Remove" })).toHaveLength(n));
  });
});
