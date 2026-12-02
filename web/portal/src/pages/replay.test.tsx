// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn } from "../test/harness";

const tokens = { "GET /v1/tenants/t1/scim/tokens": { body: { scim_base_url: "https://x/scim", items: [] } } };

async function createToken(reply: ReturnType<typeof problem>) {
  const view = renderPortal("/t/t1/scim", {
    ...signedIn("owner"),
    ...tokens,
    "GET /v1/tenants/t1/scim/group-mappings": { body: { items: [] } },
    "GET /v1/tenants/t1/apps": { body: { items: [] } },
    "POST /v1/tenants/t1/scim/tokens": reply,
  });
  fireEvent.click(await screen.findByRole("button", { name: "New token" }));
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Okta" } });
  fireEvent.click(screen.getByRole("button", { name: "Create" }));
  return view;
}

describe("a request for a secret that is answered 409", () => {
  it("explains a replay and fetches the list again", async () => {
    const { calls } = await createToken(problem(409, "idempotency-replay-unavailable", "the response is not kept"));
    await screen.findByText(/already ran, and its reply held a secret/);
    await waitFor(() => expect(calls.filter((c) => c === "GET /v1/tenants/t1/scim/tokens")).toHaveLength(2));
    expect(screen.queryByLabelText("SCIM token")).toBeNull();
  });

  it("explains a request that is still running", async () => {
    await createToken(problem(409, "idempotency-in-flight", "a request with this key is running"));
    await screen.findByText(/still running/);
  });

  it("shows the server's detail for any other conflict", async () => {
    await createToken(problem(409, "conflict", "a token with this name exists"));
    await screen.findByText("a token with this name exists");
  });
});
