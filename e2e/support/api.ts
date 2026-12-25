// SPDX-License-Identifier: Apache-2.0
// What the tests need beside the browser: Keycloak's admin API, maturad's API with a signed-in user's token, the
// token endpoint (to prove a secret works) and Mailpit.
import { expect } from "@playwright/test";
import { KEYCLOAK, MAILPIT, MATURA, PASSWORD, REALM } from "./env";

async function json<T>(res: Response, what: string): Promise<T> {
  const text = await res.text();
  if (!res.ok) throw new Error(`${what}: ${res.status} ${text}`);
  return (text ? JSON.parse(text) : undefined) as T;
}

export async function keycloakAdmin() {
  const t = await json<{ access_token: string }>(
    await fetch(`${KEYCLOAK}/realms/master/protocol/openid-connect/token`, {
      method: "POST",
      body: new URLSearchParams({ grant_type: "password", client_id: "admin-cli", username: "admin", password: "admin" }),
    }),
    "Keycloak admin token",
  );
  const headers = { Authorization: `Bearer ${t.access_token}`, "Content-Type": "application/json" };
  const base = `${KEYCLOAK}/admin/realms/matura`;
  const clientOf = async (clientId: string) => {
    const [client] = await json<{ id: string; attributes?: Record<string, string> }[]>(await fetch(`${base}/clients?clientId=${encodeURIComponent(clientId)}`, { headers }), `find ${clientId}`);
    if (!client) throw new Error(`the realm has no client ${clientId}`);
    return client;
  };
  return {
    /** How long the access tokens of a client live, in place of the realm's five minutes. */
    async setTokenLife(clientId: string, seconds: number) {
      const client = await clientOf(clientId);
      const body = JSON.stringify({ ...client, attributes: { ...client.attributes, "access.token.lifespan": String(seconds) } });
      await json(await fetch(`${base}/clients/${client.id}`, { method: "PUT", headers, body }), `token life of ${clientId}`);
    },
    /** Tokens of a client also name this audience, such as an agent that may exchange them. */
    async addAudience(clientId: string, audience: string) {
      const body = JSON.stringify({
        name: `audience ${audience}`, protocol: "openid-connect", protocolMapper: "oidc-audience-mapper",
        config: { "included.client.audience": audience, "access.token.claim": "true" },
      });
      await json(await fetch(`${base}/clients/${(await clientOf(clientId)).id}/protocol-mappers/models`, { method: "POST", headers, body }), `audience of ${clientId}`);
    },
    /** A public app client as a production realm needs one: PKCE, the app as audience and Matura's mapper. */
    async createAppClient(clientId: string, url: string) {
      const mapper = (name: string, protocolMapper: string, config: Record<string, string>) => ({ name, protocol: "openid-connect", protocolMapper, config });
      const res = await fetch(`${base}/clients`, {
        method: "POST",
        headers,
        body: JSON.stringify({
          clientId, enabled: true, publicClient: true, standardFlowEnabled: true, directAccessGrantsEnabled: false,
          redirectUris: [`${url}/*`], webOrigins: [url], attributes: { "pkce.code.challenge.method": "S256" },
          protocolMappers: [
            mapper("audience", "oidc-audience-mapper", { "included.client.audience": clientId, "access.token.claim": "true" }),
            mapper("matura tenant and permissions", "matura-token-mapper", {}),
          ],
        }),
      });
      if (res.status !== 201 && res.status !== 409) throw new Error(`create client ${clientId}: ${res.status} ${await res.text()}`);
    },
    /** Gives a user who exists the realm role matura-operator. */
    async grantOperator(email: string) {
      const [user] = await json<{ id: string }[]>(await fetch(`${base}/users?exact=true&email=${encodeURIComponent(email)}`, { headers }), `find ${email}`);
      const role = await json(await fetch(`${base}/roles/matura-operator`, { headers }), "operator role");
      await json(await fetch(`${base}/users/${user!.id}/role-mappings/realm`, { method: "POST", headers, body: JSON.stringify([role]) }), "grant operator");
    },
    /** A user with a verified email and PASSWORD; operator adds the realm role matura-operator. */
    async createUser(email: string, firstName: string, operator = false) {
      const res = await fetch(`${base}/users`, {
        method: "POST",
        headers,
        body: JSON.stringify({ username: email, email, firstName, lastName: "E2E", enabled: true, emailVerified: true, credentials: [{ type: "password", value: PASSWORD, temporary: false }] }),
      });
      if (res.status !== 201) throw new Error(`create ${email}: ${res.status} ${await res.text()}`);
      if (!operator) return;
      const id = res.headers.get("Location")!.split("/").pop()!;
      const role = await json(await fetch(`${base}/roles/matura-operator`, { headers }), "operator role");
      await json(await fetch(`${base}/users/${id}/role-mappings/realm`, { method: "POST", headers, body: JSON.stringify([role]) }), "grant operator");
    },
  };
}

/** maturad's API as the owner of token. */
export function api(token: string) {
  return caller(`Bearer ${token}`);
}

/** maturad's API as an app's backend, with its client id and one of its secrets. */
export function appApi(clientId: string, secret: string) {
  return caller(`Basic ${Buffer.from(`${clientId}:${secret}`).toString("base64")}`);
}

function caller(authorization: string) {
  return async <T = any>(method: string, path: string, body?: unknown): Promise<T> =>
    json<T>(
      await fetch(MATURA + path, {
        method,
        headers: { Authorization: authorization, "Content-Type": "application/json" },
        body: body === undefined ? undefined : JSON.stringify(body),
      }),
      `${method} ${path}`,
    );
}

/** The status of a client-credentials request: 200 while the secret works, 401 once it does not. */
export async function clientCredentials(clientId: string, secret: string): Promise<number> {
  const res = await fetch(`${REALM}/protocol/openid-connect/token`, {
    method: "POST",
    // an agent without app roles names the audience it wants a token for
    body: new URLSearchParams({ grant_type: "client_credentials", client_id: clientId, client_secret: secret, audience: "matura-api" }),
  });
  return res.status;
}

/** The text of the newest message to address whose subject contains part. */
export async function mailTo(address: string, part: string): Promise<string> {
  let text = "";
  await expect
    .poll(
      async () => {
        const list = await json<{ messages?: { ID: string; Subject: string }[] }>(await fetch(`${MAILPIT}/api/v1/search?query=${encodeURIComponent(`to:${address}`)}`), "search mail");
        const m = list.messages?.find((x) => x.Subject.includes(part));
        if (m) text = (await json<{ Text: string }>(await fetch(`${MAILPIT}/api/v1/message/${m.ID}`), "read mail")).Text;
        return !!m;
      },
      { message: `an email to ${address} about "${part}"`, timeout: 30_000 },
    )
    .toBe(true);
  return text;
}

export function linkIn(text: string, prefix: string): string {
  const link = text.split(/\s+/).find((w) => w.startsWith(prefix));
  if (!link) throw new Error(`no link starting ${prefix} in:\n${text}`);
  return link;
}
