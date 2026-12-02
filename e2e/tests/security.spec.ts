// SPDX-License-Identifier: Apache-2.0
// The security policy on Settings, the SSO-only switch without a connection, and the operator lifting an allow-list.
import { api, keycloakAdmin } from "../support/api";
import { expect, loaded, seed, signIn, test, visit } from "../support/portal";
import { tokenOf } from "../support/people";

test("owner: sets a security policy; the operator lifts the IP allow-list", async ({ as, fresh, problems }) => {
  test.setTimeout(120_000);
  problems.expectHttp(422, /\/security-policy$/); // the refused allow-list
  problems.expectHttp(404, /\/sso$/); // no identity provider connected
  const { run } = seed();
  // an organisation of this test's own: the policy must not get in other tests' way
  const email = `owner-guarded-${run}@portal.e2e.test`;
  await (await keycloakAdmin()).createUser(email, "Guarded");
  const owner = await fresh();
  await owner.goto("/portal/account");
  await signIn(owner, email);
  const call = api(await tokenOf(owner));
  const name = `Guarded ${run}`;
  const tenant = await call("POST", "/v1/tenants", { slug: `guarded-${run}`, name });

  await visit(owner, `/t/${tenant.id}/settings`, "Settings");
  const sso = owner.getByRole("region", { name: "Single sign-on only" });
  await expect(sso.getByRole("checkbox")).toBeDisabled();
  await expect(sso).toContainText("Connect an identity provider first");

  const form = owner.getByRole("form", { name: "Security policy" });
  await form.getByLabel("IP allow-list").fill("192.0.2.0/24");
  await form.getByRole("button", { name: "Save security policy" }).click();
  await expect(form.getByRole("alert")).toContainText(/must include your own address \(.+\)/);

  await form.getByLabel("IP allow-list").fill("0.0.0.0/0\n::/0");
  await form.getByLabel("Longest sign-in, in minutes").fill("600");
  await form.getByRole("button", { name: "Save security policy" }).click();
  await expect(owner.getByText("Security policy saved")).toBeVisible();
  await owner.reload();
  await loaded(owner, "Settings");
  await expect(form.getByLabel("Longest sign-in, in minutes")).toHaveValue("600");

  const operator = await as("operator");
  await visit(operator, `/operator/tenants/${tenant.id}`, name);
  const section = operator.getByRole("region", { name: "IP allow-list" });
  await expect(section).toContainText("0.0.0.0/0");
  await section.getByRole("button", { name: "Lift IP allow-list" }).click();
  await operator.getByRole("dialog").getByRole("button", { name: "Lift it" }).click();
  await expect(section).toContainText("may connect from any address");
  const policy = await call("GET", `/v1/tenants/${tenant.id}/security-policy`);
  expect(policy.ip_allowlist).toEqual([]);
  expect(policy.session_max_age).toBe(36_000);
});
