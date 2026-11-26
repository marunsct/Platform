// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { MaturaAPI, MaturaAPIError } from "../src/index.js";
import { stubServer, type Seen } from "./helpers.js";

describe("myTenants", () => {
  it("asks with the user's token, never with the app's secret", async () => {
    const acme = { id: "t1", slug: "acme", name: "Acme", selectable: true, app_enabled: true };
    const srv = await stubServer((req: Seen): [number, unknown] => {
      assert.equal(req.method, "GET");
      assert.equal(req.url, "/v1/me/tenants");
      if (req.headers.authorization !== "Bearer user.token") return [401, { detail: "invalid access token" }];
      return [200, { items: [acme] }];
    });
    try {
      const api = new MaturaAPI({ baseUrl: srv.url + "/", clientId: "notes", clientSecret: "s" });
      assert.deepEqual(await api.myTenants("user.token"), [acme]);
      await assert.rejects(api.myTenants("other"), (e) => e instanceof MaturaAPIError && e.status === 401);
      await assert.rejects(api.myTenants(""), TypeError);
      assert.equal(srv.seen.length, 2);
    } finally {
      await srv.close();
    }
  });
});
