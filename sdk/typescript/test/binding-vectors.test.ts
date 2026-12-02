// SPDX-License-Identifier: Apache-2.0
/** The bindings section of the shared vectors (docs/contract/test-vectors.json). */

import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { MaturaAPI, MaturaAPIError } from "../src/index.js";
import { stubServer, VECTORS, type Seen } from "./helpers.js";

describe("binding vectors", () => {
  const { app, calls } = VECTORS.bindings;
  assert.ok(calls.length > 0);

  for (const call of calls) {
    it(call.operation, async () => {
      const server = await stubServer((_: Seen) => [call.status, call.response]);
      try {
        const api = new MaturaAPI({ baseUrl: server.url, clientId: app, clientSecret: "s" });
        const a = call.args;
        const operations: Record<string, () => Promise<unknown>> = {
          bindings: async () => ({ items: await api.bindings(app, a.tenant) }),
          binding: () => api.binding(app, a.tenant, a.service),
          register_binding: () => api.registerBinding(app, a.tenant, a.service,
            { locationLabel: a.location_label, databaseName: a.database_name, schemaName: a.schema_name }),
          binding_ready: () => api.bindingReady(app, a.tenant, a.service),
          binding_deleted: () => api.bindingDeleted(app, a.tenant, a.service),
          binding_credentials: () => api.bindingCredentials(app, a.tenant, a.service, a.purpose),
          app_binding_credentials: () => api.appBindingCredentials(app, a.service, a.purpose),
        };
        const operation = operations[call.operation];
        assert.ok(operation, `unknown operation ${call.operation}`);
        if (call.status >= 400) {
          await assert.rejects(operation(), (e: unknown) => e instanceof MaturaAPIError && e.status === call.status);
        } else {
          assert.deepEqual(await operation(), call.response);
        }
        assert.equal(server.seen.length, 1);
        const seen = server.seen[0]!;
        const url = new URL(seen.url, "http://x");
        assert.deepEqual(
          { method: seen.method, path: url.pathname, query: Object.fromEntries(url.searchParams),
            body: seen.body ? JSON.parse(seen.body) : null },
          call.request);
      } finally {
        await server.close();
      }
    });
  }

  it("asks for no tenant's credentials without a tenant", async () => {
    const api = new MaturaAPI({ baseUrl: "http://127.0.0.1:1", clientId: app, clientSecret: "s" });
    await assert.rejects(api.bindingCredentials(app, "", "main"), TypeError);
  });
});
